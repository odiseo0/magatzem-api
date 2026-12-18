package application_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func TestBatchQuarantineAndRelease(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 10)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)
	movSvc := application.NewMovementService(pool, repo, auditRepo, wsSvc)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	locSvc.WithClock(func() time.Time { return now })
	itemSvc.WithClock(func() time.Time { return now })
	movSvc.WithClock(func() time.Time { return now })

	managerID := mustV7(t)
	operatorID := mustV7(t)
	wsID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'quar-mgr@magatzem.test', 'Quar Manager'),
		       ($2, 'quar-op@magatzem.test', 'Quar Operator')
	`, managerID, operatorID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS Quarantine', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'member', 'granted', 'granted', 'granted', 'none'),
			($4, $2, $5, 'member', 'granted', 'granted', 'none', 'none')
	`, mustV7(t), wsID, managerID, mustV7(t), operatorID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	mgr := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: managerID}
	op := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: operatorID}

	loc, err := locSvc.Create(ctx, mgr, wsID, application.CreateLocationInput{
		Name: "Rack Q", Code: "R-Q", LocationType: domain.LocationTypeRack,
	})
	if err != nil {
		t.Fatalf("create loc: %v", err)
	}
	item, err := itemSvc.Create(ctx, mgr, wsID, application.CreateItemInput{
		Name: "Suero", ItemKind: domain.ItemKindExpirableConsumable, Category: "Med", BaseUnit: domain.BaseUnitBottle,
	})
	if err != nil {
		t.Fatalf("create item: %v", err)
	}

	b1Code := "Q-01"
	b1Exp := "2027-01-15"
	b2Code := "Q-02"
	b2Exp := "2027-03-15"
	b1Res, err := movSvc.Record(ctx, op, wsID, application.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 3, BatchCode: &b1Code, ExpiresAt: &b1Exp,
	})
	if err != nil {
		t.Fatalf("seed batch 1: %v", err)
	}
	b1 := b1Res.Batches[0]

	b2Res, err := movSvc.Record(ctx, op, wsID, application.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 3, BatchCode: &b2Code, ExpiresAt: &b2Exp,
	})
	if err != nil {
		t.Fatalf("seed batch 2: %v", err)
	}
	b2 := b2Res.Batches[0]

	// Operator without inventory_manage cannot quarantine; empty quarantineReason rejected.
	if _, err := movSvc.QuarantineBatch(ctx, op, wsID, b1.ID, application.QuarantineBatchInput{
		ExpectedVersion: b1.Version, QuarantineReason: "Sospecha",
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("operator quarantine: got %v, want ErrForbidden", err)
	}
	if _, err := movSvc.QuarantineBatch(ctx, mgr, wsID, b1.ID, application.QuarantineBatchInput{
		ExpectedVersion: b1.Version, QuarantineReason: "   ",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("blank quarantineReason: got %v, want ErrValidation", err)
	}

	// Quarantine b1 -> blocks explicit usage and skips b1 during FEFO (consumes from b2 instead).
	quarantined, err := movSvc.QuarantineBatch(ctx, mgr, wsID, b1.ID, application.QuarantineBatchInput{
		ExpectedVersion: b1.Version, QuarantineReason: "Cadena de frio",
	})
	if err != nil {
		t.Fatalf("QuarantineBatch: %v", err)
	}
	if quarantined.Status != domain.BatchStatusQuarantined || quarantined.Version != 2 || quarantined.QuarantineReason == nil || *quarantined.QuarantineReason != "Cadena de frio" {
		t.Fatalf("unexpected quarantined batch: %+v", quarantined)
	}

	if _, err := movSvc.Record(ctx, op, wsID, application.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: domain.MovementUsageOut,
		QtyDelta: -1, BatchID: &b1.ID,
	}); !errors.Is(err, domain.ErrQuarantinedBatchBlocked) {
		t.Fatalf("explicit quarantined batch: got %v, want ErrQuarantinedBatchBlocked", err)
	}

	fefoOut, err := movSvc.Record(ctx, op, wsID, application.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: domain.MovementUsageOut, QtyDelta: -1,
	})
	if err != nil || *fefoOut.Movements[0].BatchID != b2.ID {
		t.Fatalf("expected FEFO to skip quarantined b1 and pick b2 (%s), got (%+v, %v)", b2.ID, fefoOut, err)
	}

	// Stale expectedVersion on release -> ErrVersionConflict.
	if _, err := movSvc.ReleaseBatch(ctx, mgr, wsID, b1.ID, application.ReleaseBatchInput{
		ExpectedVersion: 1,
	}); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale release: got %v, want ErrVersionConflict", err)
	}

	// Release b1 restores active status and FEFO priority.
	released, err := movSvc.ReleaseBatch(ctx, mgr, wsID, b1.ID, application.ReleaseBatchInput{
		ExpectedVersion: 2,
	})
	if err != nil {
		t.Fatalf("ReleaseBatch: %v", err)
	}
	if released.Status != domain.BatchStatusActive || released.Version != 3 || released.QuarantineReason != nil {
		t.Fatalf("unexpected released batch: %+v", released)
	}

	fefoOut2, err := movSvc.Record(ctx, op, wsID, application.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: domain.MovementUsageOut, QtyDelta: -1,
	})
	if err != nil || *fefoOut2.Movements[0].BatchID != b1.ID {
		t.Fatalf("expected FEFO to pick released b1 (%s), got (%+v, %v)", b1.ID, fefoOut2, err)
	}

	// Expired batch cannot be released; depleted batch cannot be quarantined.
	expCode := "Q-EXP"
	expPast := "2026-12-10"
	movSvc.WithClock(func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) })
	expSeed, err := movSvc.Record(ctx, op, wsID, application.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 1, BatchCode: &expCode, ExpiresAt: &expPast,
	})
	movSvc.WithClock(func() time.Time { return now })
	if err != nil {
		t.Fatalf("seed expired batch: %v", err)
	}
	qExp, err := movSvc.QuarantineBatch(ctx, mgr, wsID, expSeed.Batches[0].ID, application.QuarantineBatchInput{
		ExpectedVersion: 1, QuarantineReason: "Vencido",
	})
	if err != nil {
		t.Fatalf("quarantine expired batch: %v", err)
	}
	if _, err := movSvc.ReleaseBatch(ctx, mgr, wsID, qExp.ID, application.ReleaseBatchInput{
		ExpectedVersion: qExp.Version,
	}); !errors.Is(err, domain.ErrExpiredBatchBlocked) {
		t.Fatalf("release expired batch: got %v, want ErrExpiredBatchBlocked", err)
	}

	// Deplete remaining 2 units of b1, then verify quarantine rejects depleted batch.
	if _, err := movSvc.Record(ctx, op, wsID, application.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: domain.MovementUsageOut, QtyDelta: -2, BatchID: &b1.ID,
	}); err != nil {
		t.Fatalf("deplete b1: %v", err)
	}
	if _, err := movSvc.QuarantineBatch(ctx, mgr, wsID, b1.ID, application.QuarantineBatchInput{
		ExpectedVersion: 5, QuarantineReason: "Late",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("quarantine depleted batch: got %v, want ErrValidation", err)
	}
}

func TestMovementConcurrencyNoNegativeStock(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 30)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)
	movSvc := application.NewMovementService(pool, repo, auditRepo, wsSvc)

	userID := mustV7(t)
	wsID := mustV7(t)
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name) VALUES ($1, 'conc-stock@magatzem.test', 'Conc Stock')`, userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency) VALUES ($1, 'WS Conc Stock', 'UTC', 'USD')`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsID, userID); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	caller := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: userID}
	loc, err := locSvc.Create(ctx, caller, wsID, application.CreateLocationInput{
		Name: "Pick A", Code: "P-A", LocationType: domain.LocationTypeBin,
	})
	if err != nil {
		t.Fatalf("create loc: %v", err)
	}

	// Test both consumable and expirable_consumable (2 + 3 = 5) under 20 concurrent -1 workers.
	consItem, err := itemSvc.Create(ctx, caller, wsID, application.CreateItemInput{
		Name: "Tornillo 8mm", ItemKind: domain.ItemKindConsumable, Category: "Ferreteria", BaseUnit: domain.BaseUnitUnit,
	})
	if err != nil {
		t.Fatalf("create consumable item: %v", err)
	}
	if _, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
		ItemID: consItem.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 5,
	}); err != nil {
		t.Fatalf("seed consumable stock: %v", err)
	}

	expItem, err := itemSvc.Create(ctx, caller, wsID, application.CreateItemInput{
		Name: "Jeringa 5ml", ItemKind: domain.ItemKindExpirableConsumable, Category: "Med", BaseUnit: domain.BaseUnitUnit,
	})
	if err != nil {
		t.Fatalf("create expirable item: %v", err)
	}
	c1, e1 := "C-1", "2028-01-01"
	c2, e2 := "C-2", "2028-06-01"
	if _, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 2, BatchCode: &c1, ExpiresAt: &e1,
	}); err != nil {
		t.Fatalf("seed exp batch 1: %v", err)
	}
	if _, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 3, BatchCode: &c2, ExpiresAt: &e2,
	}); err != nil {
		t.Fatalf("seed exp batch 2: %v", err)
	}

	for _, tc := range []struct {
		name   string
		itemID uuid.UUID
	}{
		{"consumable", consItem.ID},
		{"expirable_consumable", expItem.ID},
	} {
		const workers = 20
		start := make(chan struct{})
		errs := make(chan error, workers)
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				<-start
				_, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
					ItemID: tc.itemID, LocationID: loc.ID, MovementKind: domain.MovementUsageOut, QtyDelta: -1,
				})
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)

		successes := 0
		insufficient := 0
		for err := range errs {
			switch {
			case err == nil:
				successes++
			case errors.Is(err, domain.ErrInsufficientStock):
				insufficient++
			default:
				t.Fatalf("%s unexpected concurrent error: %v", tc.name, err)
			}
		}
		if successes != 5 || insufficient != 15 {
			t.Fatalf("%s: successes=%d insufficient=%d, want 5 and 15", tc.name, successes, insufficient)
		}

		var qtyOnHand, usageCount, kardexSum int
		if err := pool.QueryRow(ctx, `
			SELECT
				(SELECT qty_on_hand FROM magatzem.stock_balances WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3),
				(SELECT COUNT(*) FROM magatzem.inventory_movements WHERE workspace_id = $1 AND item_id = $2 AND movement_kind = 'usage_out'),
				(SELECT COALESCE(SUM(qty_delta), 0)::int FROM magatzem.inventory_movements WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3)
		`, wsID, tc.itemID, loc.ID).Scan(&qtyOnHand, &usageCount, &kardexSum); err != nil {
			t.Fatalf("%s verify final invariants: %v", tc.name, err)
		}
		if qtyOnHand != 0 || usageCount != 5 || kardexSum != qtyOnHand {
			t.Fatalf("%s invariant mismatch: qtyOnHand=%d usageCount=%d kardexSum=%d", tc.name, qtyOnHand, usageCount, kardexSum)
		}
	}
}

func TestMovementConcurrencyOppositeTransfersNoDeadlock(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 30)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)
	movSvc := application.NewMovementService(pool, repo, auditRepo, wsSvc)

	userID := mustV7(t)
	wsID := mustV7(t)
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name) VALUES ($1, 'conc-xfer@magatzem.test', 'Conc Xfer')`, userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency) VALUES ($1, 'WS Conc Xfer', 'UTC', 'USD')`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsID, userID); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	caller := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: userID}
	locA, err := locSvc.Create(ctx, caller, wsID, application.CreateLocationInput{
		Name: "Loc A", Code: "X-A", LocationType: domain.LocationTypeBin,
	})
	if err != nil {
		t.Fatalf("create locA: %v", err)
	}
	locB, err := locSvc.Create(ctx, caller, wsID, application.CreateLocationInput{
		Name: "Loc B", Code: "X-B", LocationType: domain.LocationTypeBin,
	})
	if err != nil {
		t.Fatalf("create locB: %v", err)
	}

	// 1. Consumable opposite transfers: 10 A->B and 10 B->A simultaneously.
	consItem, err := itemSvc.Create(ctx, caller, wsID, application.CreateItemInput{
		Name: "Tuerca M6", ItemKind: domain.ItemKindConsumable, Category: "Ferreteria", BaseUnit: domain.BaseUnitUnit,
	})
	if err != nil {
		t.Fatalf("create consumable: %v", err)
	}
	if _, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
		ItemID: consItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 20,
	}); err != nil {
		t.Fatalf("seed locA consumable: %v", err)
	}
	if _, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
		ItemID: consItem.ID, LocationID: locB.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 20,
	}); err != nil {
		t.Fatalf("seed locB consumable: %v", err)
	}

	// 2. Expirable opposite transfers: 6 A->B and 6 B->A simultaneously.
	expItem, err := itemSvc.Create(ctx, caller, wsID, application.CreateItemInput{
		Name: "Solucion Salina", ItemKind: domain.ItemKindExpirableConsumable, Category: "Med", BaseUnit: domain.BaseUnitBottle,
	})
	if err != nil {
		t.Fatalf("create expirable: %v", err)
	}
	bcA, expA := "XF-A", "2028-02-01"
	bcB, expB := "XF-B", "2028-03-01"
	if _, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 12, BatchCode: &bcA, ExpiresAt: &expA,
	}); err != nil {
		t.Fatalf("seed locA expirable: %v", err)
	}
	if _, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locB.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 12, BatchCode: &bcB, ExpiresAt: &expB,
	}); err != nil {
		t.Fatalf("seed locB expirable: %v", err)
	}

	runSymmetric := func(name string, itemID uuid.UUID, pairs int, initialPerLoc int) {
		totalWorkers := pairs * 2
		start := make(chan struct{})
		errs := make(chan error, totalWorkers)
		var wg sync.WaitGroup
		wg.Add(totalWorkers)

		for i := 0; i < pairs; i++ {
			go func() {
				defer wg.Done()
				<-start
				_, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
					ItemID: itemID, LocationID: locA.ID, TargetLocationID: &locB.ID,
					MovementKind: domain.MovementTransferOut, QtyDelta: -1,
				})
				errs <- err
			}()
			go func() {
				defer wg.Done()
				<-start
				_, err := movSvc.Record(ctx, caller, wsID, application.RecordMovementInput{
					ItemID: itemID, LocationID: locB.ID, TargetLocationID: &locA.ID,
					MovementKind: domain.MovementTransferOut, QtyDelta: -1,
				})
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)

		for err := range errs {
			if err != nil {
				t.Fatalf("%s opposite transfer failed (possible deadlock): %v", name, err)
			}
		}

		var balA, balB, sumA, sumB int
		if err := pool.QueryRow(ctx, `
			SELECT
				(SELECT qty_on_hand FROM magatzem.stock_balances WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3),
				(SELECT qty_on_hand FROM magatzem.stock_balances WHERE workspace_id = $1 AND item_id = $2 AND location_id = $4),
				(SELECT COALESCE(SUM(qty_delta), 0)::int FROM magatzem.inventory_movements WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3),
				(SELECT COALESCE(SUM(qty_delta), 0)::int FROM magatzem.inventory_movements WHERE workspace_id = $1 AND item_id = $2 AND location_id = $4)
		`, wsID, itemID, locA.ID, locB.ID).Scan(&balA, &balB, &sumA, &sumB); err != nil {
			t.Fatalf("%s verify conservation: %v", name, err)
		}
		if balA != initialPerLoc || balB != initialPerLoc || sumA != balA || sumB != balB {
			t.Fatalf("%s conservation mismatch: balA=%d balB=%d sumA=%d sumB=%d (want %d)", name, balA, balB, sumA, sumB, initialPerLoc)
		}
	}

	runSymmetric("consumable", consItem.ID, 10, 20)
	runSymmetric("expirable_consumable", expItem.ID, 6, 12)
}
