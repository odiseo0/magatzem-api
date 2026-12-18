package application_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	rfidapp "github.com/odiseo0/magatzem-api/internal/rfid/application"
	rfidrepo "github.com/odiseo0/magatzem-api/internal/rfid/repository"
	syncapp "github.com/odiseo0/magatzem-api/internal/sync/application"
	syncdomain "github.com/odiseo0/magatzem-api/internal/sync/domain"
	syncrepo "github.com/odiseo0/magatzem-api/internal/sync/repository"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return json.RawMessage(b)
}

func TestOperationsAllPhase1ActionsAndMixedBatch(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 15)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	irepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, irepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, irepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, irepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, irepo, auditRepo, wsSvc)

	srepo := syncrepo.NewPostgresRepository()
	readSvc := syncapp.NewReadService(pool, srepo, wsSvc)
	opsSvc := syncapp.NewOperationsService(pool, srepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)

	fixedNow := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	for _, setClk := range []func(func() time.Time){
		locSvc.WithClock, supSvc.WithClock, itemSvc.WithClock, movSvc.WithClock, readSvc.WithClock, opsSvc.WithClock,
	} {
		setClk(func() time.Time { return fixedNow })
	}

	ownerID := mustV7(t)
	wsID := mustV7(t)
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name) VALUES ($1, 'ops-owner@magatzem.test', 'Ops Owner')`, ownerID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency) VALUES ($1, 'Ops WS', 'America/Caracas', 'USD')`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsID, ownerID); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	locID := mustV7(t)
	supID := mustV7(t)
	itemID := mustV7(t)
	uomID := mustV7(t)

	// 1. Execute all catalog/entity creation & update actions plus initial receipt.
	res1, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_win_01",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionCreateLocation,
				Payload: mustJSON(t, map[string]any{
					"id": locID, "name": "Rack Principal", "code": "RP-01", "locationType": "rack",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpdateLocation,
				Payload: mustJSON(t, map[string]any{
					"locationId": locID, "expectedVersion": 1, "name": "Rack Principal v2",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionCreateSupplier,
				Payload: mustJSON(t, map[string]any{
					"id": supID, "name": "Prov Alfa",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpdateSupplier,
				Payload: mustJSON(t, map[string]any{
					"supplierId": supID, "expectedVersion": 1, "avgLeadTimeDays": 3,
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionCreateItem,
				Payload: mustJSON(t, map[string]any{
					"id": itemID, "name": "Solución Salina", "itemKind": "expirable_consumable",
					"category": "Farmacia", "baseUnit": "bottle", "preferredSupplierId": supID, "defaultLocationId": locID,
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpdateItem,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "expectedVersion": 1, "minStock": 2, "parLevel": 10,
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertItemUom,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "id": uomID, "uomCode": "BOX6", "uomLabel": "Caja x6",
					"factorToBase": 6, "usageRole": "purchase",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertItemUom,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "expectedVersion": 1, "uomCode": "BOX6", "uomLabel": "Caja x6 Actualizada",
					"factorToBase": 6, "usageRole": "storage",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "locationId": locID, "movementKind": "purchase_in",
					"captureMethod": "manual", "qtyDelta": 5, "batchCode": "SAL-01", "expiresAt": "2027-03-01",
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("Process batch 1: %v", err)
	}
	var prevCursor int64
	for i, rec := range res1.Results {
		if rec.Status != syncdomain.ReceiptApplied || rec.Cursor == nil || *rec.Cursor <= prevCursor {
			t.Fatalf("op %d receipt=%+v (prevCursor=%d), want applied with strictly increasing cursor", i, rec, prevCursor)
		}
		prevCursor = *rec.Cursor
	}

	snapAfter1, err := readSvc.Snapshot(ctx, owner, wsID)
	if err != nil {
		t.Fatalf("Snapshot after batch 1: %v", err)
	}
	if len(snapAfter1.Batches) != 1 || snapAfter1.ItemUOMs[0].UOMLabel != "Caja x6 Actualizada" {
		t.Fatalf("unexpected state after batch 1: batches=%+v uoms=%+v", snapAfter1.Batches, snapAfter1.ItemUOMs)
	}
	batchID := snapAfter1.Batches[0].ID

	// 2. QuarantineBatch + ReleaseBatch.
	res2, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_win_01",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionQuarantineBatch,
				Payload: mustJSON(t, map[string]any{
					"batchId": batchID, "expectedVersion": 1, "quarantineReason": "Inspección visual",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionReleaseBatch,
				Payload: mustJSON(t, map[string]any{
					"batchId": batchID, "expectedVersion": 2,
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("Process batch 2 (quarantine/release): %v", err)
	}
	for i, rec := range res2.Results {
		if rec.Status != syncdomain.ReceiptApplied || rec.Cursor == nil {
			t.Fatalf("quarantine/release op %d receipt=%+v, want applied", i, rec)
		}
	}

	// 3. Mixed batch with INSUFFICIENT_STOCK + valid movement + VERSION_CONFLICT + online-only actions.
	opOverdraw := mustV7(t)
	opValidUse := mustV7(t)
	opStaleLoc := mustV7(t)
	opOnlineOnly := mustV7(t)
	opOnlineToken := mustV7(t)
	mixedBatch := syncapp.ProcessOperationsInput{
		DeviceID: "dev_win_01",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opOverdraw,
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "locationId": locID, "movementKind": "usage_out",
					"captureMethod": "qr", "qtyDelta": -10,
				}),
			},
			{
				OperationID: opValidUse,
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "locationId": locID, "movementKind": "usage_out",
					"captureMethod": "qr", "qtyDelta": -2,
				}),
			},
			{
				OperationID: opStaleLoc,
				Action:      syncdomain.ActionUpdateLocation,
				Payload: mustJSON(t, map[string]any{
					"locationId": locID, "expectedVersion": 1, "name": "Stale Overwrite",
				}),
			},
			{
				OperationID: opOnlineOnly,
				Action:      syncdomain.ActionSetMemberPermissions,
				Payload:     mustJSON(t, map[string]any{"userId": ownerID}),
			},
			{
				OperationID: opOnlineToken,
				Action:      syncdomain.ActionCreateIntegrationToken,
				Payload:     mustJSON(t, map[string]any{"name": "blocked"}),
			},
		},
	}

	firstMixed, err := opsSvc.Process(ctx, owner, wsID, mixedBatch)
	if err != nil {
		t.Fatalf("Process mixed batch: %v", err)
	}
	if len(firstMixed.Results) != 5 {
		t.Fatalf("expected 5 receipts, got %d", len(firstMixed.Results))
	}
	if firstMixed.Results[0].Status != syncdomain.ReceiptConflict || firstMixed.Results[0].ErrorCode == nil || *firstMixed.Results[0].ErrorCode != "INSUFFICIENT_STOCK" {
		t.Fatalf("op 0 receipt=%+v, want conflict INSUFFICIENT_STOCK", firstMixed.Results[0])
	}
	if firstMixed.Results[1].Status != syncdomain.ReceiptApplied || firstMixed.Results[1].Cursor == nil {
		t.Fatalf("op 1 receipt=%+v, want applied", firstMixed.Results[1])
	}
	if firstMixed.Results[2].Status != syncdomain.ReceiptConflict || firstMixed.Results[2].ErrorCode == nil || *firstMixed.Results[2].ErrorCode != "VERSION_CONFLICT" {
		t.Fatalf("op 2 receipt=%+v, want conflict VERSION_CONFLICT", firstMixed.Results[2])
	}
	if firstMixed.Results[3].Status != syncdomain.ReceiptRejected || firstMixed.Results[4].Status != syncdomain.ReceiptRejected {
		t.Fatalf("online-only ops must be rejected: op3=%+v op4=%+v", firstMixed.Results[3], firstMixed.Results[4])
	}

	// Repeat exact same mixed batch -> identical receipts and balance still 3 (5 - 2).
	replayMixed, err := opsSvc.Process(ctx, owner, wsID, mixedBatch)
	if err != nil {
		t.Fatalf("Replay mixed batch: %v", err)
	}
	firstJSON, err := json.Marshal(firstMixed.Results)
	if err != nil {
		t.Fatalf("marshal first results: %v", err)
	}
	replayJSON, err := json.Marshal(replayMixed.Results)
	if err != nil {
		t.Fatalf("marshal replay results: %v", err)
	}
	if string(firstJSON) != string(replayJSON) {
		t.Fatalf("replay mismatch:\nfirst=%s\nreplay=%s", firstJSON, replayJSON)
	}

	var qtyOnHand int
	if err := pool.QueryRow(ctx, `SELECT qty_on_hand FROM magatzem.stock_balances WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3`, wsID, itemID, locID).Scan(&qtyOnHand); err != nil {
		t.Fatalf("query balance: %v", err)
	}
	if qtyOnHand != 3 {
		t.Fatalf("qtyOnHand=%d, want 3 after valid -2 movement and replay", qtyOnHand)
	}

	// Reusing opValidUse with a different action returns rejected without mutating receipt.
	mismatchRes, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_win_01",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opValidUse,
				Action:      syncdomain.ActionUpdateLocation,
				Payload:     mustJSON(t, map[string]any{"locationId": locID, "expectedVersion": 2, "name": "Hijack"}),
			},
		},
	})
	if err != nil {
		t.Fatalf("action mismatch replay: %v", err)
	}
	if mismatchRes.Results[0].Status != syncdomain.ReceiptRejected {
		t.Fatalf("expected rejected receipt on action mismatch, got %+v", mismatchRes.Results[0])
	}
}

func TestOperationsCrossEndpointReplayConcurrencyAndRBAC(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 15)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	irepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, irepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, irepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, irepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, irepo, auditRepo, wsSvc)

	srepo := syncrepo.NewPostgresRepository()
	opsSvc := syncapp.NewOperationsService(pool, srepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)

	ownerID := mustV7(t)
	useOnlyID := mustV7(t)
	outsiderID := mustV7(t)
	wsID := mustV7(t)
	wsOtherID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'cross-owner@magatzem.test', 'Cross Owner'),
		       ($2, 'cross-use@magatzem.test', 'Cross Use'),
		       ($3, 'cross-out@magatzem.test', 'Cross Out')
	`, ownerID, useOnlyID, outsiderID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Cross WS', 'UTC', 'USD'),
		       ($2, 'Other WS', 'UTC', 'USD')
	`, wsID, wsOtherID); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($4, $2, $5, 'member', 'granted', 'granted', 'none', 'none'),
			($6, $7, $8, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsID, ownerID, mustV7(t), useOnlyID, mustV7(t), wsOtherID, outsiderID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	useOnly := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: useOnlyID}
	outsider := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: outsiderID}

	loc, err := locSvc.Create(ctx, owner, wsID, invapp.CreateLocationInput{
		Name: "Dock 1", Code: "D-01", LocationType: invdomain.LocationTypeBin,
	})
	if err != nil {
		t.Fatalf("create loc: %v", err)
	}
	item, err := itemSvc.Create(ctx, owner, wsID, invapp.CreateItemInput{
		Name: "Cinta Adhesiva", ItemKind: invdomain.ItemKindConsumable, Category: "Empaque", BaseUnit: invdomain.BaseUnitRoll,
	})
	if err != nil {
		t.Fatalf("create item: %v", err)
	}

	// Direction 1: POST /v1/movements (Record) -> replay via sync/operations.
	opDirect := mustV7(t)
	if _, err := movSvc.Record(ctx, owner, wsID, invapp.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: invdomain.MovementPurchaseIn,
		CaptureMethod: invdomain.CaptureMethodManual, QtyDelta: 5, OperationID: &opDirect,
	}); err != nil {
		t.Fatalf("direct movSvc.Record: %v", err)
	}
	replayFromSync, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_replay",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opDirect,
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": item.ID, "locationId": loc.ID, "movementKind": "purchase_in",
					"captureMethod": "manual", "qtyDelta": 5,
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("sync replay of direct movement: %v", err)
	}
	if replayFromSync.Results[0].Status != syncdomain.ReceiptApplied || replayFromSync.Results[0].Cursor == nil || *replayFromSync.Results[0].Cursor <= 0 {
		t.Fatalf("expected applied receipt with cursor from direct movement replay, got %+v", replayFromSync.Results[0])
	}

	// Direction 2: sync/operations -> replay via movSvc.Record.
	opFromSync := mustV7(t)
	syncFirst, err := opsSvc.Process(ctx, useOnly, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_replay",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opFromSync,
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": item.ID, "locationId": loc.ID, "movementKind": "usage_out",
					"captureMethod": "qr", "qtyDelta": -1,
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("syncFirst Process: %v", err)
	}
	if syncFirst.Results[0].Status != syncdomain.ReceiptApplied {
		t.Fatalf("expected applied, got %+v", syncFirst.Results[0])
	}
	directReplay, err := movSvc.Record(ctx, useOnly, wsID, invapp.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: invdomain.MovementUsageOut,
		CaptureMethod: invdomain.CaptureMethodQR, QtyDelta: -1, OperationID: &opFromSync,
	})
	if err != nil {
		t.Fatalf("directReplay movSvc.Record: %v", err)
	}
	if !directReplay.IdempotentReplay {
		t.Fatalf("expected IdempotentReplay=true when replaying sync operation on POST /v1/movements")
	}

	// Concurrent retry burst: 10 goroutines submitting the exact same operationId.
	opBurst := mustV7(t)
	burstPayload := mustJSON(t, map[string]any{
		"itemId": item.ID, "locationId": loc.ID, "movementKind": "usage_out",
		"captureMethod": "qr", "qtyDelta": -1,
	})
	const workers = 10
	type burstOutcome struct {
		rec syncdomain.OperationReceipt
		err error
	}
	outcomes := make([]burstOutcome, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			<-start
			res, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
				DeviceID: fmt.Sprintf("dev_%d", i),
				Operations: []syncdomain.OperationEnvelope{
					{OperationID: opBurst, Action: syncdomain.ActionRecordMovement, Payload: burstPayload},
				},
			})
			if err != nil {
				outcomes[i] = burstOutcome{err: err}
				return
			}
			outcomes[i] = burstOutcome{rec: res.Results[0]}
		}()
	}
	close(start)
	wg.Wait()

	var sharedCursor int64
	for i, o := range outcomes {
		if o.err != nil {
			t.Fatalf("worker %d err: %v", i, o.err)
		}
		if o.rec.Status != syncdomain.ReceiptApplied || o.rec.Cursor == nil {
			t.Fatalf("worker %d receipt=%+v, want applied", i, o.rec)
		}
		if sharedCursor == 0 {
			sharedCursor = *o.rec.Cursor
		} else if *o.rec.Cursor != sharedCursor {
			t.Fatalf("worker %d cursor=%d, want %d", i, *o.rec.Cursor, sharedCursor)
		}
	}

	// Verify final balance = 5 - 1 - 1 = 3 and exactly 3 Kardex movements.
	var bal int
	if err := pool.QueryRow(ctx, `SELECT qty_on_hand FROM magatzem.stock_balances WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3`, wsID, item.ID, loc.ID).Scan(&bal); err != nil {
		t.Fatalf("query balance: %v", err)
	}
	if bal != 3 {
		t.Fatalf("final balance=%d, want 3", bal)
	}

	// Per-operation RBAC check: useOnly can run usage_out but gets rejected on CreateLocation.
	rbacBatch, err := opsSvc.Process(ctx, useOnly, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_use",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": item.ID, "locationId": loc.ID, "movementKind": "usage_out",
					"captureMethod": "manual", "qtyDelta": -1,
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionCreateLocation,
				Payload: mustJSON(t, map[string]any{
					"name": "Unauthorized Rack", "code": "UNAUTH-1", "locationType": "rack",
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("rbacBatch: %v", err)
	}
	if rbacBatch.Results[0].Status != syncdomain.ReceiptApplied {
		t.Fatalf("expected op0 applied for useOnly, got %+v", rbacBatch.Results[0])
	}
	if rbacBatch.Results[1].Status != syncdomain.ReceiptRejected || rbacBatch.Results[1].ErrorCode == nil || *rbacBatch.Results[1].ErrorCode != "FORBIDDEN_PERMISSION" {
		t.Fatalf("expected op1 rejected FORBIDDEN_PERMISSION, got %+v", rbacBatch.Results[1])
	}

	// Outsider fails immediately without inserting any receipt row.
	opOutsider := mustV7(t)
	if _, err := opsSvc.Process(ctx, outsider, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_out",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opOutsider,
				Action:      syncdomain.ActionCreateLocation,
				Payload:     mustJSON(t, map[string]any{"name": "X", "code": "X", "locationType": "bin"}),
			},
		},
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("outsider Process got %v, want ErrForbidden", err)
	}
	var recCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM magatzem.sync_operation_receipts WHERE operation_id = $1`, opOutsider).Scan(&recCount); err != nil {
		t.Fatalf("count outsider receipts: %v", err)
	}
	if recCount != 0 {
		t.Fatalf("expected 0 receipts written for outsider, got %d", recCount)
	}
}

func TestOperationsHardeningAndConcurrentSyncLog(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 15)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	irepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, irepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, irepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, irepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, irepo, auditRepo, wsSvc)

	srepo := syncrepo.NewPostgresRepository()
	readSvc := syncapp.NewReadService(pool, srepo, wsSvc)
	opsSvc := syncapp.NewOperationsService(pool, srepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)

	ownerID := mustV7(t)
	readOnlyID := mustV7(t)
	useOnlyID := mustV7(t)
	wsID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'hard-owner@magatzem.test', 'Hard Owner'),
		       ($2, 'hard-read@magatzem.test', 'Hard Read'),
		       ($3, 'hard-use@magatzem.test', 'Hard Use')
	`, ownerID, readOnlyID, useOnlyID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Hardening WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none'),
			($6, $2, $7, 'member', 'granted', 'granted', 'none', 'none')
	`, mustV7(t), wsID, ownerID, mustV7(t), readOnlyID, mustV7(t), useOnlyID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	readOnly := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: readOnlyID}
	useOnly := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: useOnlyID}

	// Integration token with ONLY inventory:read: blocked on Process, valid WorkspaceContext on Snapshot.
	readTokView, err := wsSvc.CreateIntegrationToken(ctx, owner, wsID, "ReadBot", []string{wsdomain.ScopeInventoryRead}, nil)
	if err != nil {
		t.Fatalf("CreateIntegrationToken: %v", err)
	}
	readTokPrincipal := authdomain.Principal{
		Kind:               authdomain.PrincipalIntegrationToken,
		WorkspaceID:        wsID,
		IntegrationTokenID: readTokView.ID,
	}
	if _, err := opsSvc.Process(ctx, readTokPrincipal, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "tok_bot",
		Operations: []syncdomain.OperationEnvelope{
			{OperationID: mustV7(t), Action: syncdomain.ActionCreateLocation, Payload: json.RawMessage(`{"name":"X","code":"X","locationType":"bin"}`)},
		},
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("inventory:read token Process got %v, want ErrForbidden", err)
	}
	tokSnap, err := readSvc.Snapshot(ctx, readTokPrincipal, wsID)
	if err != nil {
		t.Fatalf("integration token Snapshot: %v", err)
	}
	if tokSnap.Workspace.Role != "integration" ||
		tokSnap.Workspace.Permissions.InventoryRead != wsdomain.PermissionGranted ||
		tokSnap.Workspace.Permissions.InventoryUse != wsdomain.PermissionNone ||
		tokSnap.Workspace.Permissions.InventoryManage != wsdomain.PermissionNone ||
		tokSnap.Workspace.Permissions.AnalyticsRead != wsdomain.PermissionNone {
		t.Fatalf("unexpected integration WorkspaceContext in Snapshot: %+v", tokSnap.Workspace)
	}

	// Owner creates location & item with UOM BOX6.
	locID := mustV7(t)
	itemID := mustV7(t)
	opLoc := mustV7(t)
	opMovConflict := mustV7(t)
	if _, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_owner",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opLoc,
				Action:      syncdomain.ActionCreateLocation,
				Payload:     json.RawMessage(fmt.Sprintf(`{"id":%q,"name":"Zone A","code":"Z-01","locationType":"zone"}`, locID)),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionCreateItem,
				Payload: mustJSON(t, map[string]any{
					"id": itemID, "name": "Jeringa", "itemKind": "consumable", "category": "Med", "baseUnit": "box",
					"uoms": []map[string]any{
						{"uomCode": "BOX6", "uomLabel": "Caja x6", "factorToBase": 6, "usageRole": "purchase"},
					},
				}),
			},
			{
				OperationID: opMovConflict,
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "locationId": locID, "movementKind": "usage_out",
					"captureMethod": "manual", "qtyDelta": -2,
				}),
			},
		},
	}); err != nil {
		t.Fatalf("owner setup Process: %v", err)
	}

	// 1. RBAC bypass regression: useOnly / readOnly CANNOT replay owner's existing receipts or pollute receipts table.
	opUnauthEmpty := mustV7(t)
	opUnauthOnline := mustV7(t)
	useProbe, err := opsSvc.Process(ctx, useOnly, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_probe",
		Operations: []syncdomain.OperationEnvelope{
			{OperationID: opLoc, Action: syncdomain.ActionCreateLocation, Payload: json.RawMessage(`{"name":"Z"}`)},
		},
	})
	if err != nil {
		t.Fatalf("useOnly probe Process: %v", err)
	}
	if useProbe.Results[0].Status != syncdomain.ReceiptRejected || useProbe.Results[0].ErrorCode == nil || *useProbe.Results[0].ErrorCode != "FORBIDDEN_PERMISSION" || useProbe.Results[0].Cursor != nil {
		t.Fatalf("expected un-leaked FORBIDDEN_PERMISSION for useOnly replay of opLoc, got %+v", useProbe.Results[0])
	}

	readProbe, err := opsSvc.Process(ctx, readOnly, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_read_probe",
		Operations: []syncdomain.OperationEnvelope{
			{OperationID: opMovConflict, Action: syncdomain.ActionRecordMovement, Payload: json.RawMessage(`{"movementKind":"usage_out"}`)},
			{OperationID: opUnauthEmpty, Action: syncdomain.ActionCreateLocation, Payload: json.RawMessage(`{}`)},
			{OperationID: opUnauthOnline, Action: syncdomain.ActionSetMemberPermissions, Payload: json.RawMessage(`{}`)},
		},
	})
	if err != nil {
		t.Fatalf("readOnly probe Process: %v", err)
	}
	for i, r := range readProbe.Results {
		if r.Status != syncdomain.ReceiptRejected || r.ErrorCode == nil || *r.ErrorCode != "FORBIDDEN_PERMISSION" || len(r.Details) > 0 {
			t.Fatalf("readOnly op %d must reject with FORBIDDEN_PERMISSION and no details, got %+v", i, r)
		}
	}
	var leakedReceipts int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM magatzem.sync_operation_receipts WHERE operation_id IN ($1, $2)`, opUnauthEmpty, opUnauthOnline).Scan(&leakedReceipts); err != nil {
		t.Fatalf("count leaked receipts: %v", err)
	}
	if leakedReceipts != 0 {
		t.Fatalf("unauthorized user polluted sync_operation_receipts with %d rows", leakedReceipts)
	}

	// 2. RequestHash regression: equivalent key order succeeds on replay; mutated parameters reject without altering stored receipt.
	reorderedReplay, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_owner_2",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opLoc,
				Action:      syncdomain.ActionCreateLocation,
				Payload:     json.RawMessage(fmt.Sprintf(`{ "locationType" : "zone", "code": "Z-01", "name": "Zone A", "id": %q }`, locID)),
			},
		},
	})
	if err != nil || reorderedReplay.Results[0].Status != syncdomain.ReceiptApplied {
		t.Fatalf("reordered retry failed: err=%v res=%+v", err, reorderedReplay)
	}

	tamperedLoc, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_owner_2",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opLoc,
				Action:      syncdomain.ActionCreateLocation,
				Payload:     json.RawMessage(fmt.Sprintf(`{"id":%q,"name":"TAMPERED","code":"Z-99","locationType":"zone"}`, locID)),
			},
		},
	})
	if err != nil || tamperedLoc.Results[0].Status != syncdomain.ReceiptRejected || *tamperedLoc.Results[0].ErrorCode != "VALIDATION_ERROR" {
		t.Fatalf("expected tampered CreateLocation to reject cleanly, got err=%v res=%+v", err, tamperedLoc)
	}

	opDirectMov := mustV7(t)
	if _, err := movSvc.Record(ctx, owner, wsID, invapp.RecordMovementInput{
		ItemID: itemID, LocationID: locID, MovementKind: invdomain.MovementPurchaseIn,
		CaptureMethod: invdomain.CaptureMethodManual, QtyDelta: 10, OperationID: &opDirectMov,
	}); err != nil {
		t.Fatalf("direct Record: %v", err)
	}
	tamperedMov, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_owner_2",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: opDirectMov,
				Action:      syncdomain.ActionRecordMovement,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "locationId": locID, "movementKind": "purchase_in",
					"captureMethod": "manual", "qtyDelta": 999,
				}),
			},
		},
	})
	if err != nil || tamperedMov.Results[0].Status != syncdomain.ReceiptRejected || *tamperedMov.Results[0].ErrorCode != "VALIDATION_ERROR" {
		t.Fatalf("expected tampered RecordMovement to reject cleanly, got err=%v res=%+v", err, tamperedMov)
	}

	// Verify deviceId was persisted in sync_operation_receipts.
	var storedDevice string
	if err := pool.QueryRow(ctx, `SELECT response_json->>'deviceId' FROM magatzem.sync_operation_receipts WHERE operation_id = $1`, opLoc).Scan(&storedDevice); err != nil {
		t.Fatalf("read stored deviceId: %v", err)
	}
	if storedDevice != "dev_owner" {
		t.Fatalf("stored deviceId=%q, want dev_owner", storedDevice)
	}

	// 3. UpsertItemUom case-variant uomCode rejection + JSON decode sanitization.
	uomAndDecodeRes, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_owner",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertItemUom,
				Payload: mustJSON(t, map[string]any{
					"itemId": itemID, "id": mustV7(t), "uomCode": "box6", "uomLabel": "Dup Box",
					"factorToBase": 12, "usageRole": "storage",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionRecordMovement,
				Payload:     json.RawMessage(`{"itemId":"` + itemID.String() + `","locationId":"` + locID.String() + `","movementKind":"usage_out","qtyDelta":"not_an_int"}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("uomAndDecode Process: %v", err)
	}
	if uomAndDecodeRes.Results[0].Status != syncdomain.ReceiptRejected || uomAndDecodeRes.Results[0].Details["field"] != "uoms.uomCode" {
		t.Fatalf("expected uoms.uomCode case-variant duplicate error, got %+v", uomAndDecodeRes.Results[0])
	}
	if uomAndDecodeRes.Results[1].Status != syncdomain.ReceiptRejected ||
		uomAndDecodeRes.Results[1].Details["field"] != "qtyDelta" ||
		strings.Contains(uomAndDecodeRes.Results[1].Message, "syncRecordMovementPayload") {
		t.Fatalf("expected sanitized JSON type error without struct name, got %+v", uomAndDecodeRes.Results[1])
	}

	// 4. Concurrent UpdateItem (UOM reconcile) + RecordMovement + Snapshot/Changes without deadlocks or missed deltas.
	snapBase, err := readSvc.Snapshot(ctx, owner, wsID)
	if err != nil {
		t.Fatalf("snapBase: %v", err)
	}
	const movWorkers = 6
	errCh := make(chan error, movWorkers+2)
	var concWG sync.WaitGroup
	concWG.Add(movWorkers + 2)
	for i := 0; i < movWorkers; i++ {
		i := i
		go func() {
			defer concWG.Done()
			_, e := movSvc.Record(ctx, owner, wsID, invapp.RecordMovementInput{
				ItemID: itemID, LocationID: locID, MovementKind: invdomain.MovementUsageOut,
				CaptureMethod: invdomain.CaptureMethodManual, QtyDelta: -1,
				Reason: func() *string { s := fmt.Sprintf("conc-%d", i); return &s }(),
			})
			errCh <- e
		}()
	}
	go func() {
		defer concWG.Done()
		uoms := []invapp.ItemUOMWriteInput{
			{UOMCode: "BOX6", UOMLabel: "Caja x6", FactorToBase: 6, UsageRole: invdomain.UOMUsageRolePurchase},
			{UOMCode: "PACK24", UOMLabel: "Pack x24", FactorToBase: 24, UsageRole: invdomain.UOMUsageRoleStorage},
		}
		_, e := itemSvc.Update(ctx, owner, wsID, itemID, invapp.UpdateItemInput{
			ExpectedVersion: 1,
			UOMs:            invdomain.Optional[[]invapp.ItemUOMWriteInput]{Set: true, Value: &uoms},
		})
		errCh <- e
	}()
	var midSnap syncdomain.SyncSnapshot
	go func() {
		defer concWG.Done()
		s, e := readSvc.Snapshot(ctx, owner, wsID)
		midSnap = s
		errCh <- e
	}()
	concWG.Wait()
	close(errCh)
	for e := range errCh {
		if e != nil {
			t.Fatalf("concurrent writer/snapshot error: %v", e)
		}
	}

	allChanges, err := readSvc.Changes(ctx, owner, wsID, syncapp.ListChangesInput{Cursor: snapBase.Cursor, Limit: 500})
	if err != nil {
		t.Fatalf("allChanges after conc: %v", err)
	}
	var postMidChanges syncdomain.SyncChangesResult
	postMidChanges, err = readSvc.Changes(ctx, owner, wsID, syncapp.ListChangesInput{Cursor: midSnap.Cursor, Limit: 500})
	if err != nil {
		t.Fatalf("postMidChanges: %v", err)
	}
	preMidCount := 0
	for _, ch := range allChanges.Changes {
		if ch.Seq <= midSnap.Cursor {
			preMidCount++
		}
	}
	if preMidCount+len(postMidChanges.Changes) != len(allChanges.Changes) {
		t.Fatalf("snapshot/changes split lost or duplicated deltas: pre=%d post=%d total=%d midCursor=%d",
			preMidCount, len(postMidChanges.Changes), len(allChanges.Changes), midSnap.Cursor)
	}
}

func TestOperationsAllPhase2ActionsAndRBAC(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 12)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	irepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, irepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, irepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, irepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, irepo, auditRepo, wsSvc)
	tplSvc := invapp.NewAlertTemplateService(pool, irepo, auditRepo, wsSvc)
	incSvc := invapp.NewIncidentService(pool, irepo, auditRepo, wsSvc)
	ccSvc := invapp.NewCycleCountService(pool, irepo, movSvc, auditRepo, wsSvc)
	restockSvc := invapp.NewRestockService(pool, irepo, movSvc, incSvc, auditRepo, wsSvc)
	rfidSvc := rfidapp.NewService(pool, rfidrepo.NewPostgresRepository(), auditRepo, wsSvc)

	srepo := syncrepo.NewPostgresRepository()
	opsSvc := syncapp.NewOperationsService(pool, srepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)
	opsSvc.WithPhase2Mutators(tplSvc, ccSvc, incSvc, restockSvc, rfidSvc)

	fixedNow := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	for _, setClk := range []func(func() time.Time){
		locSvc.WithClock, supSvc.WithClock, itemSvc.WithClock, movSvc.WithClock,
		tplSvc.WithClock, incSvc.WithClock, ccSvc.WithClock, restockSvc.WithClock, rfidSvc.WithClock, opsSvc.WithClock,
	} {
		setClk(func() time.Time { return fixedNow })
	}

	ownerID := mustV7(t)
	wsID := mustV7(t)
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name) VALUES ($1, 'p2-owner@magatzem.test', 'P2 Owner')`, ownerID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency) VALUES ($1, 'P2 Sync WS', 'UTC', 'USD')`, wsID); err != nil {
		t.Fatalf("seed ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsID, ownerID); err != nil {
		t.Fatalf("seed member: %v", err)
	}
	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	createdTok, err := wsSvc.CreateIntegrationToken(ctx, owner, wsID, "bot", []string{
		wsdomain.ScopeInventoryRead, wsdomain.ScopeInventoryUse, wsdomain.ScopeInventoryManage,
	}, nil)
	if err != nil {
		t.Fatalf("CreateIntegrationToken: %v", err)
	}
	itPrincipal := authdomain.Principal{
		Kind:               authdomain.PrincipalIntegrationToken,
		IntegrationTokenID: createdTok.ID,
		WorkspaceID:        wsID,
		Scopes:             createdTok.Scopes,
	}

	loc, err := locSvc.Create(ctx, owner, wsID, invapp.CreateLocationInput{Name: "Zone P2", Code: "Z-P2", LocationType: invdomain.LocationTypeZone})
	if err != nil {
		t.Fatalf("create loc: %v", err)
	}
	sup, err := supSvc.Create(ctx, owner, wsID, invapp.CreateSupplierInput{Name: "Prov P2"})
	if err != nil {
		t.Fatalf("create sup: %v", err)
	}
	consItem, err := itemSvc.Create(ctx, owner, wsID, invapp.CreateItemInput{
		Name: "Hammer", ItemKind: invdomain.ItemKindConsumable, Category: "Tools", BaseUnit: invdomain.BaseUnitUnit, DefaultLocationID: &loc.ID,
	})
	if err != nil {
		t.Fatalf("create consItem: %v", err)
	}
	expItem, err := itemSvc.Create(ctx, owner, wsID, invapp.CreateItemInput{
		Name: "Drops", ItemKind: invdomain.ItemKindExpirableConsumable, Category: "Pharma", BaseUnit: invdomain.BaseUnitBottle, DefaultLocationID: &loc.ID,
	})
	if err != nil {
		t.Fatalf("create expItem: %v", err)
	}

	tagID := mustV7(t)
	incID := mustV7(t)
	ccGoodID := mustV7(t)
	ccBadID := mustV7(t)
	orderID := mustV7(t)
	orderItemID := mustV7(t)

	// 1. All 9 Phase 2 sync actions in one ordered batch (with negative & conflict cases inline).
	batchRes, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_phase2",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionApplyStarterTemplate,
				Payload:     mustJSON(t, map[string]any{"profile": "hardware_store"}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionRegisterRfidTag,
				Payload: mustJSON(t, map[string]any{
					"id": tagID, "epc": "E280P20001", "tagType": "uhf", "targetType": "item_unit", "itemId": consItem.ID,
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpdateRfidTag,
				Payload: mustJSON(t, map[string]any{
					"tagId": tagID, "expectedVersion": 1, "status": "detached",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpdateRfidTag, // Stale expectedVersion -> VERSION_CONFLICT
				Payload: mustJSON(t, map[string]any{
					"tagId": tagID, "expectedVersion": 1, "status": "lost",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionRegisterRfidTag, // Duplicate EPC -> DUPLICATE_EPC
				Payload: mustJSON(t, map[string]any{
					"epc": "e280p20001", "tagType": "uhf", "targetType": "item_unit", "itemId": consItem.ID,
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionCreateIncident,
				Payload: mustJSON(t, map[string]any{
					"id": incID, "incidentType": "damaged", "itemId": consItem.ID, "locationId": loc.ID, "notes": "Box crushed",
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionResolveIncident,
				Payload: mustJSON(t, map[string]any{
					"incidentId": incID, "status": "resolved", "notes": "Replaced",
				}),
			},
		{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionSubmitCycleCount,
				Payload: mustJSON(t, map[string]any{
					"cycleCountId": ccGoodID, "locationId": loc.ID,
					"lines": []map[string]any{{"itemId": consItem.ID, "locationId": loc.ID, "countedQty": 4, "captureMethod": "manual"}},
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionSubmitCycleCount, // Positive expirable delta without batch -> BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT
				Payload: mustJSON(t, map[string]any{
					"cycleCountId": ccBadID, "locationId": loc.ID,
					"lines": []map[string]any{{"itemId": expItem.ID, "locationId": loc.ID, "countedQty": 2, "captureMethod": "manual"}},
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertRestockOrder,
				Payload: mustJSON(t, map[string]any{
					"orderId": orderID, "supplierId": sup.ID, "blindReceiving": true,
					"items": []map[string]any{{"id": orderItemID, "itemId": consItem.ID, "destinationLocationId": loc.ID, "requestedQty": 10}},
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionSendRestockOrder,
				Payload: mustJSON(t, map[string]any{
					"orderId": orderID, "expectedVersion": 1,
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionReceiveRestockOrder,
				Payload: mustJSON(t, map[string]any{
					"orderId": orderID, "expectedVersion": 2,
					"lines": []map[string]any{{"orderItemId": orderItemID, "countedQty": 7, "captureMethod": "manual"}},
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("Phase 2 batch Process: %v", err)
	}
	wantStatuses := []struct {
		status syncdomain.ReceiptStatus
		code   string
	}{
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptConflict, "VERSION_CONFLICT"},
		{syncdomain.ReceiptRejected, "DUPLICATE_EPC"},
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptRejected, "BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT"},
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptApplied, ""},
		{syncdomain.ReceiptApplied, ""},
	}
	if len(batchRes.Results) != len(wantStatuses) {
		t.Fatalf("results len=%d, want %d", len(batchRes.Results), len(wantStatuses))
	}
	for i, w := range wantStatuses {
		got := batchRes.Results[i]
		if got.Status != w.status {
			t.Fatalf("op[%d] status=%s (code=%v msg=%q), want %s", i, got.Status, got.ErrorCode, got.Message, w.status)
		}
		if w.code != "" && (got.ErrorCode == nil || *got.ErrorCode != w.code) {
			t.Fatalf("op[%d] errorCode=%v, want %s", i, got.ErrorCode, w.code)
		}
	}

	// 2. Human-only actions reject integration tokens with FORBIDDEN_PERMISSION.
	itRes, err := opsSvc.Process(ctx, itPrincipal, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "bot_1",
		Operations: []syncdomain.OperationEnvelope{
			{OperationID: mustV7(t), Action: syncdomain.ActionSubmitCycleCount, Payload: json.RawMessage(`{"cycleCountId":"` + uuid.Must(uuid.NewV7()).String() + `","lines":[]}`)},
			{OperationID: mustV7(t), Action: syncdomain.ActionUpsertRestockOrder, Payload: json.RawMessage(`{"orderId":"` + uuid.Must(uuid.NewV7()).String() + `","items":[]}`)},
			{OperationID: mustV7(t), Action: syncdomain.ActionSendRestockOrder, Payload: json.RawMessage(`{"orderId":"` + orderID.String() + `"}`)},
			{OperationID: mustV7(t), Action: syncdomain.ActionReceiveRestockOrder, Payload: json.RawMessage(`{"orderId":"` + orderID.String() + `","lines":[]}`)},
		},
	})
	if err != nil {
		t.Fatalf("integration token batch: %v", err)
	}
	for i, r := range itRes.Results {
		if r.Status != syncdomain.ReceiptRejected || r.ErrorCode == nil || *r.ErrorCode != "FORBIDDEN_PERMISSION" {
			t.Fatalf("human-only op[%d] allowed integration token: %+v", i, r)
		}
	}

	// 3. C06 regressions: no-op ApplyStarterTemplate omits Cursor=0, missing countedQty rejects,
	//    and UpsertRestockOrder cancels a sent order without wiping supplierId/notes.
	cancelOrderID := mustV7(t)
	regRes, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_phase2",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionApplyStarterTemplate,
				Payload:     mustJSON(t, map[string]any{"profile": "hardware_store"}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionSubmitCycleCount,
				Payload:     mustJSON(t, map[string]any{"cycleCountId": mustV7(t), "lines": []map[string]any{{"itemId": consItem.ID, "locationId": loc.ID}}}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertRestockOrder,
				Payload: mustJSON(t, map[string]any{
					"orderId": cancelOrderID, "supplierId": sup.ID, "notes": "Keep this note",
					"items": []map[string]any{{"itemId": consItem.ID, "destinationLocationId": loc.ID, "requestedQty": 3}},
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionSendRestockOrder,
				Payload:     mustJSON(t, map[string]any{"orderId": cancelOrderID, "expectedVersion": 1}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertRestockOrder,
				Payload:     mustJSON(t, map[string]any{"orderId": cancelOrderID, "expectedVersion": 2, "status": "cancelled"}),
			},
		},
	})
	if err != nil {
		t.Fatalf("C06 regression batch: %v", err)
	}
	if regRes.Results[0].Status != syncdomain.ReceiptApplied || regRes.Results[0].Cursor != nil {
		t.Fatalf("idempotent ApplyStarterTemplate must have applied & Cursor=nil, got %+v", regRes.Results[0])
	}
	if regRes.Results[1].Status != syncdomain.ReceiptRejected || regRes.Results[1].Details["field"] != "lines.countedQty" {
		t.Fatalf("missing countedQty must reject lines.countedQty, got %+v", regRes.Results[1])
	}
	if regRes.Results[4].Status != syncdomain.ReceiptApplied {
		t.Fatalf("cancelling sent order via UpsertRestockOrder failed: %+v", regRes.Results[4])
	}
	var keptSupplier *uuid.UUID
	var keptNotes *string
	if err := pool.QueryRow(ctx, `SELECT supplier_id, notes FROM magatzem.restock_orders WHERE workspace_id = $1 AND id = $2`, wsID, cancelOrderID).Scan(&keptSupplier, &keptNotes); err != nil {
		t.Fatalf("read cancelled restock order: %v", err)
	}
	if keptSupplier == nil || *keptSupplier != sup.ID || keptNotes == nil || *keptNotes != "Keep this note" {
		t.Fatalf("UpsertRestockOrder wiped supplier/notes: supplier=%v notes=%v", keptSupplier, keptNotes)
	}

	// 4. Null rejection on UpdateRfidTag and bidirectional REST <-> Sync idempotency on SubmitCycleCount.
	ccRestID := mustV7(t)
	ccRestOpID := mustV7(t)
	if _, err := ccSvc.Start(ctx, owner, wsID, invapp.StartCycleCountInput{ID: &ccRestID, LocationID: &loc.ID}); err != nil {
		t.Fatalf("start REST cycle count: %v", err)
	}
	ccRestRes, err := ccSvc.Submit(ctx, owner, wsID, ccRestID, invapp.SubmitCycleCountInput{
		OperationID: &ccRestOpID,
		Lines: []invapp.CycleCountLineInput{
			{ItemID: consItem.ID, LocationID: &loc.ID, CountedQty: 4, CaptureMethod: invdomain.CaptureMethodManual},
		},
	})
	if err != nil {
		t.Fatalf("submit REST cycle count: %v", err)
	}
	if ccRestRes.IdempotentReplay {
		t.Fatal("initial REST cycle count submit should not be flagged as replay")
	}

	crossRes, err := opsSvc.Process(ctx, owner, wsID, syncapp.ProcessOperationsInput{
		DeviceID: "dev_cross",
		Operations: []syncdomain.OperationEnvelope{
			{
				OperationID: ccRestOpID,
				Action:      syncdomain.ActionSubmitCycleCount,
				Payload: mustJSON(t, map[string]any{
					"cycleCountId": ccRestID,
					"lines":        []map[string]any{{"itemId": consItem.ID, "locationId": loc.ID, "countedQty": 4, "captureMethod": "manual"}},
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpdateRfidTag,
				Payload:     mustJSON(t, map[string]any{"tagId": tagID, "expectedVersion": 2, "epc": nil}),
			},
			{
				OperationID: batchRes.Results[7].OperationID, // Sync SubmitCycleCount with mismatched abcScope -> rejected!
				Action:      syncdomain.ActionSubmitCycleCount,
				Payload: mustJSON(t, map[string]any{
					"cycleCountId": ccGoodID, "locationId": loc.ID, "abcScope": "B",
					"lines": []map[string]any{{"itemId": consItem.ID, "locationId": loc.ID, "countedQty": 4, "captureMethod": "manual"}},
				}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertRestockOrder,
				Payload:     mustJSON(t, map[string]any{"orderId": orderID, "expectedVersion": 3, "blindReceiving": nil}),
			},
			{
				OperationID: mustV7(t),
				Action:      syncdomain.ActionUpsertRestockOrder,
				Payload: mustJSON(t, map[string]any{
					"orderId": mustV7(t), "expectedVersion": 2,
					"items": []map[string]any{{"itemId": consItem.ID, "destinationLocationId": loc.ID, "requestedQty": 1}},
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("cross-replay & null rfid batch: %v", err)
	}
	if crossRes.Results[0].Status != syncdomain.ReceiptApplied {
		t.Fatalf("REST->Sync SubmitCycleCount replay expected applied, got %+v", crossRes.Results[0])
	}
	if crossRes.Results[1].Status != syncdomain.ReceiptRejected || crossRes.Results[1].Details["field"] != "epc" {
		t.Fatalf("UpdateRfidTag null epc expected rejected field=epc, got %+v", crossRes.Results[1])
	}
	if crossRes.Results[2].Status != syncdomain.ReceiptRejected || crossRes.Results[2].Details["field"] != "operationId" {
		t.Fatalf("mismatched abcScope SubmitCycleCount replay expected rejected field=operationId, got %+v", crossRes.Results[2])
	}
	if crossRes.Results[3].Status != syncdomain.ReceiptRejected || crossRes.Results[3].Details["field"] != "blindReceiving" {
		t.Fatalf("UpsertRestockOrder null blindReceiving expected rejected field=blindReceiving, got %+v", crossRes.Results[3])
	}
	if crossRes.Results[4].Status != syncdomain.ReceiptRejected || crossRes.Results[4].ErrorCode == nil || *crossRes.Results[4].ErrorCode != "NOT_FOUND" {
		t.Fatalf("UpsertRestockOrder non-existent expectedVersion expected NOT_FOUND, got %+v", crossRes.Results[4])
	}

	// Sync -> REST replay for the ReceiveRestockOrder operation executed in step 1 above.
	syncRecvOpID := batchRes.Results[len(batchRes.Results)-1].OperationID
	restRecvReplay, err := restockSvc.Receive(ctx, owner, wsID, orderID, invapp.ReceiveRestockOrderInput{
		ExpectedVersion: &[]int{2}[0],
		OperationID:     &syncRecvOpID,
		Lines: []invapp.ReceiveRestockLineInput{
			{OrderItemID: &orderItemID, CountedQty: &[]int{7}[0], CaptureMethod: invdomain.CaptureMethodManual},
		},
	})
	if err != nil {
		t.Fatalf("Sync->REST ReceiveRestockOrder replay: %v", err)
	}
	if !restRecvReplay.IdempotentReplay {
		t.Fatalf("expected IdempotentReplay=true when replaying Sync ReceiveRestockOrder over REST")
	}
}
