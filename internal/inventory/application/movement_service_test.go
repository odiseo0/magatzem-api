package application_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func TestMovementServiceFEFOTransfersAssetStatusAndTimezone(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 10)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)
	movSvc := application.NewMovementService(pool, repo, auditRepo, wsSvc)

	// 2026-12-18 02:00 UTC -> 2026-12-17 22:00 in America/Caracas (UTC-4), 2026-12-18 11:00 in Asia/Tokyo (UTC+9).
	fixedNow := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	locSvc.WithClock(func() time.Time { return fixedNow })
	itemSvc.WithClock(func() time.Time { return fixedNow })
	movSvc.WithClock(func() time.Time { return fixedNow })

	ownerID := mustV7(t)
	operatorID := mustV7(t)
	wsCaracas := mustV7(t)
	wsTokyo := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'mov-owner@magatzem.test', 'Mov Owner'),
		       ($2, 'mov-op@magatzem.test', 'Mov Operator')
	`, ownerID, operatorID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS Caracas', 'America/Caracas', 'USD'),
		       ($2, 'WS Tokyo', 'Asia/Tokyo', 'USD')
	`, wsCaracas, wsTokyo); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($4, $2, $5, 'member', 'granted', 'granted', 'none', 'none'),
			($6, $7, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsCaracas, ownerID, mustV7(t), operatorID, mustV7(t), wsTokyo); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	operator := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: operatorID}

	locA, err := locSvc.Create(ctx, owner, wsCaracas, application.CreateLocationInput{
		Name: "Rack A", Code: "R-A", LocationType: domain.LocationTypeRack,
	})
	if err != nil {
		t.Fatalf("create locA: %v", err)
	}
	locB, err := locSvc.Create(ctx, owner, wsCaracas, application.CreateLocationInput{
		Name: "Bin B", Code: "B-B", LocationType: domain.LocationTypeBin,
	})
	if err != nil {
		t.Fatalf("create locB: %v", err)
	}
	locTokyo, err := locSvc.Create(ctx, owner, wsTokyo, application.CreateLocationInput{
		Name: "Tokyo Bin", Code: "T-01", LocationType: domain.LocationTypeBin,
	})
	if err != nil {
		t.Fatalf("create locTokyo: %v", err)
	}

	// 1. Expirable item: receive 3 batches (1 expired, 1 expiring soon qty=2, 1 later qty=5) + 1 quarantined batch.
	expItem, err := itemSvc.Create(ctx, owner, wsCaracas, application.CreateItemInput{
		Name:     "Reactivo A",
		ItemKind: domain.ItemKindExpirableConsumable,
		Category: "Lab",
		BaseUnit: domain.BaseUnitBottle,
	})
	if err != nil {
		t.Fatalf("create expItem: %v", err)
	}

	expExpired := "2026-12-16" // already expired in Caracas (2026-12-17)
	expBoundary := "2026-12-17"
	expSoon := "2026-12-25"
	expLater := "2027-02-15"
	codeExp := "L-EXP"
	codeSoon := "L-SOON"
	codeLater := "L-LATER"
	codeQuar := "L-QUAR"

	// Purchasing an already-expired batch at fixedNow is blocked with ErrExpiredBatchBlocked.
	if _, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 3, BatchCode: &codeExp, ExpiresAt: &expExpired,
	}); !errors.Is(err, domain.ErrExpiredBatchBlocked) {
		t.Fatalf("purchase already-expired batch: got %v, want ErrExpiredBatchBlocked", err)
	}

	// Seed L-EXP while valid (2026-12-10), then return clock to fixedNow (2026-12-18T02:00Z) so it expires naturally.
	pastNow := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	movSvc.WithClock(func() time.Time { return pastNow })
	resExp, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 3, BatchCode: &codeExp, ExpiresAt: &expExpired,
	})
	movSvc.WithClock(func() time.Time { return fixedNow })
	if err != nil {
		t.Fatalf("purchase expired batch in past clock: %v", err)
	}
	expiredBatchID := resExp.Batches[0].ID

	resSoon, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 2, BatchCode: &codeSoon, ExpiresAt: &expSoon,
	})
	if err != nil {
		t.Fatalf("purchase soon batch: %v", err)
	}
	soonBatchID := resSoon.Batches[0].ID

	resLater, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 5, BatchCode: &codeLater, ExpiresAt: &expLater,
	})
	if err != nil {
		t.Fatalf("purchase later batch: %v", err)
	}
	laterBatchID := resLater.Batches[0].ID

	resQuar, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 4, BatchCode: &codeQuar, ExpiresAt: &expBoundary,
	})
	if err != nil {
		t.Fatalf("purchase quar batch: %v", err)
	}
	quarBatchID := resQuar.Batches[0].ID
	if _, err := pool.Exec(ctx, `
		UPDATE magatzem.batches SET status = 'quarantined', quarantine_reason = 'Control de calidad' WHERE id = $1
	`, quarBatchID); err != nil {
		t.Fatalf("quarantine batch: %v", err)
	}

	// Explicit usage on expired batch -> ErrExpiredBatchBlocked; on quarantined -> ErrQuarantinedBatchBlocked.
	if _, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementUsageOut,
		QtyDelta: -1, BatchID: &expiredBatchID,
	}); !errors.Is(err, domain.ErrExpiredBatchBlocked) {
		t.Fatalf("explicit expired batch: got %v, want ErrExpiredBatchBlocked", err)
	}
	if _, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementUsageOut,
		QtyDelta: -1, BatchID: &quarBatchID,
	}); !errors.Is(err, domain.ErrQuarantinedBatchBlocked) {
		t.Fatalf("explicit quarantined batch: got %v, want ErrQuarantinedBatchBlocked", err)
	}

	// Operator without inventory_manage cannot record waste_damaged.
	if _, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementWasteDamaged,
		QtyDelta: -1, BatchID: &soonBatchID,
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("operator waste_damaged: got %v, want ErrForbidden", err)
	}

	// Automatic FEFO requesting 8 exceeds eligible (2 + 5 = 7) even though total stock_balance is 14!
	_, err = movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementUsageOut, QtyDelta: -8,
	})
	var stockErr *domain.InsufficientStockError
	if !errors.As(err, &stockErr) || stockErr.AvailableQty != 7 || stockErr.RequestedDelta != -8 ||
		stockErr.ItemID == nil || *stockErr.ItemID != expItem.ID || stockErr.LocationID == nil || *stockErr.LocationID != locA.ID {
		t.Fatalf("expected InsufficientStockError(avail=7, delta=-8), got %+v (%v)", stockErr, err)
	}

	// Automatic FEFO for -4 with single operationId depletes L-SOON (2) and consumes 2 from L-LATER (5 -> 3).
	opID := mustV7(t)
	fefoRes, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementUsageOut,
		CaptureMethod: domain.CaptureMethodQR, QtyDelta: -4, OperationID: &opID,
	})
	if err != nil {
		t.Fatalf("FEFO usage_out: %v", err)
	}
	if len(fefoRes.Movements) != 2 ||
		*fefoRes.Movements[0].BatchID != soonBatchID || fefoRes.Movements[0].QtyDelta != -2 || fefoRes.Movements[0].QtyBefore != 14 || fefoRes.Movements[0].QtyAfter != 12 ||
		*fefoRes.Movements[1].BatchID != laterBatchID || fefoRes.Movements[1].QtyDelta != -2 || fefoRes.Movements[1].QtyBefore != 12 || fefoRes.Movements[1].QtyAfter != 10 {
		t.Fatalf("unexpected FEFO movements: %+v", fefoRes.Movements)
	}
	if fefoRes.StockBalances[0].QtyOnHand != 10 {
		t.Fatalf("expected balance 10, got %d", fefoRes.StockBalances[0].QtyOnHand)
	}
	if fefoRes.Batches[0].Status != domain.BatchStatusDepleted || fefoRes.Batches[0].QtyRemaining != 0 ||
		fefoRes.Batches[1].Status != domain.BatchStatusActive || fefoRes.Batches[1].QtyRemaining != 3 {
		t.Fatalf("unexpected FEFO batches: %+v", fefoRes.Batches)
	}

	// 2. Atomic transfer of expirable_consumable (2 units from locA -> locB) updates both balances & destination batch.
	trRes, err := movSvc.Record(ctx, operator, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, TargetLocationID: &locB.ID,
		MovementKind: domain.MovementTransferOut, QtyDelta: -2,
	})
	if err != nil {
		t.Fatalf("expirable transfer: %v", err)
	}
	if len(trRes.Movements) != 2 || trRes.Movements[0].MovementKind != domain.MovementTransferOut || trRes.Movements[1].MovementKind != domain.MovementTransferIn {
		t.Fatalf("unexpected transfer movements: %+v", trRes.Movements)
	}
	if trRes.StockBalances[0].QtyOnHand != 8 || trRes.StockBalances[1].QtyOnHand != 2 {
		t.Fatalf("unexpected transfer balances: %+v", trRes.StockBalances)
	}

	// ListItemBatches returns ExpiryBand classifications.
	batchList, err := movSvc.ListItemBatches(ctx, operator, wsCaracas, expItem.ID, application.ListItemBatchesInput{})
	if err != nil {
		t.Fatalf("ListItemBatches: %v", err)
	}
	if batchList.Total != 5 {
		t.Fatalf("expected 5 batches across locA and locB, got %d", batchList.Total)
	}
	if batchList.Items[0].BatchCode != codeExp || batchList.Items[0].ExpiryBand != domain.ExpiryBandExpired {
		t.Fatalf("expected first batch L-EXP expired, got %+v", batchList.Items[0])
	}

	// 3. Timezone boundary check on 2026-12-17 batch at 2026-12-18T02:00Z:
	// Caracas (2026-12-17) accepts usage_out, Tokyo (2026-12-18) rejects with ErrExpiredBatchBlocked.
	caracasBoundaryItem, err := itemSvc.Create(ctx, owner, wsCaracas, application.CreateItemInput{
		Name: "Boundary Caracas", ItemKind: domain.ItemKindExpirableConsumable, Category: "Lab", BaseUnit: domain.BaseUnitUnit,
	})
	if err != nil {
		t.Fatalf("create caracasBoundaryItem: %v", err)
	}
	cbRes, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: caracasBoundaryItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 2, BatchCode: &codeSoon, ExpiresAt: &expBoundary,
	})
	if err != nil {
		t.Fatalf("caracas boundary purchase: %v", err)
	}
	if _, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: caracasBoundaryItem.ID, LocationID: locA.ID, MovementKind: domain.MovementUsageOut,
		QtyDelta: -1, BatchID: &cbRes.Batches[0].ID,
	}); err != nil {
		t.Fatalf("caracas same-civil-day usage_out should succeed, got %v", err)
	}

	tokyoBoundaryItem, err := itemSvc.Create(ctx, owner, wsTokyo, application.CreateItemInput{
		Name: "Boundary Tokyo", ItemKind: domain.ItemKindExpirableConsumable, Category: "Lab", BaseUnit: domain.BaseUnitUnit,
	})
	if err != nil {
		t.Fatalf("create tokyoBoundaryItem: %v", err)
	}
	movSvc.WithClock(func() time.Time { return pastNow })
	tkRes, err := movSvc.Record(ctx, owner, wsTokyo, application.RecordMovementInput{
		ItemID: tokyoBoundaryItem.ID, LocationID: locTokyo.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 2, BatchCode: &codeSoon, ExpiresAt: &expBoundary,
	})
	movSvc.WithClock(func() time.Time { return fixedNow })
	if err != nil {
		t.Fatalf("tokyo boundary purchase: %v", err)
	}
	if _, err := movSvc.Record(ctx, owner, wsTokyo, application.RecordMovementInput{
		ItemID: tokyoBoundaryItem.ID, LocationID: locTokyo.ID, MovementKind: domain.MovementUsageOut,
		QtyDelta: -1, BatchID: &tkRes.Batches[0].ID,
	}); !errors.Is(err, domain.ErrExpiredBatchBlocked) {
		t.Fatalf("tokyo next-civil-day usage_out: got %v, want ErrExpiredBatchBlocked", err)
	}

	// 4. Reusable asset status change updates items.asset_status and records qty_delta = 0.
	assetOp := domain.AssetStatusOperational
	assetMaint := domain.AssetStatusMaintenance
	asset, err := itemSvc.Create(ctx, owner, wsCaracas, application.CreateItemInput{
		Name: "Balanza Analitica", ItemKind: domain.ItemKindReusableAsset, Category: "Equipo",
		BaseUnit: domain.BaseUnitUnit, AssetStatus: &assetOp,
	})
	if err != nil {
		t.Fatalf("create reusable asset: %v", err)
	}
	assetRes, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: asset.ID, LocationID: locA.ID, MovementKind: domain.MovementAssetStatusChange,
		QtyDelta: 0, NewAssetStatus: &assetMaint,
	})
	if err != nil {
		t.Fatalf("asset_status_change: %v", err)
	}
	if assetRes.Item == nil || *assetRes.Item.AssetStatus != domain.AssetStatusMaintenance || assetRes.Item.Version != 2 || assetRes.Movements[0].QtyDelta != 0 {
		t.Fatalf("unexpected asset_status_change result: %+v", assetRes)
	}

	// 5. ListItemMovements returns chronological Kardex and blocks cross-workspace access.
	movList, err := movSvc.ListItemMovements(ctx, operator, wsCaracas, expItem.ID, application.ListItemMovementsInput{})
	if err != nil || movList.Total != 8 {
		t.Fatalf("ListItemMovements: total=%d err=%v", movList.Total, err)
	}
	if _, err := movSvc.ListItemMovements(ctx, owner, wsTokyo, expItem.ID, application.ListItemMovementsInput{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-workspace ListItemMovements: got %v, want ErrNotFound", err)
	}

	// 6. waste_expired requires explicit batchId on expirable_consumable and allows writing off an expired batch.
	if _, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementWasteExpired, QtyDelta: -1,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("waste_expired without batchId: got %v, want ErrValidation", err)
	}
	wasteRes, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementWasteExpired,
		QtyDelta: -3, BatchID: &expiredBatchID,
	})
	if err != nil {
		t.Fatalf("waste_expired on expired batch: %v", err)
	}
	if wasteRes.Batches[0].Status != domain.BatchStatusDepleted || wasteRes.Batches[0].QtyRemaining != 0 || wasteRes.StockBalances[0].QtyOnHand != 5 {
		t.Fatalf("unexpected waste_expired result: %+v", wasteRes)
	}

	// 7. Fail-fast pre-tx validation on nonexistent item, int32 overflow protection, and mismatched rfidTagId.
	if _, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: mustV7(t), LocationID: locA.ID, MovementKind: domain.MovementUsageOut, QtyDelta: 0,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("qtyDelta=0 on nonexistent item should return ErrValidation, got %v", err)
	}
	if _, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: math.MaxInt32, BatchCode: &codeLater, ExpiresAt: &expLater,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("stock balance overflow should return ErrValidation, got %v", err)
	}

	otherTagID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, item_id, status)
		VALUES ($1, $2, 'E280OTHERITEM01', 'uhf', 'item_unit', $3, 'active')
	`, otherTagID, wsCaracas, asset.ID); err != nil {
		t.Fatalf("seed rfid_tag: %v", err)
	}
	if _, err := movSvc.Record(ctx, owner, wsCaracas, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: locA.ID, MovementKind: domain.MovementUsageOut,
		QtyDelta: -1, RFIDTagID: &otherTagID,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("mismatched rfidTagId item: got %v, want ErrValidation", err)
	}

	// 8. Phase 2 channel RBAC & FK linkage (CycleCountID -> inventory_use, ScanSessionID -> rfid:ingest).
	memberUseOnly := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES ($1, 'https://auth.test/', 'sub-mov-use', 'mov-use@magatzem.test', NULL, 'Use Only', 'active')
	`, memberUseOnly); err != nil {
		t.Fatalf("seed memberUseOnly: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage)
		VALUES ($1, $2, $3, 'member', 'granted', 'granted', 'none')
	`, mustV7(t), wsCaracas, memberUseOnly); err != nil {
		t.Fatalf("seed memberUseOnly membership: %v", err)
	}
	usePrincipal := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: memberUseOnly}

	// Direct cycle_count_adjustment without CycleCountID still requires inventory_manage.
	if _, err := movSvc.Record(ctx, usePrincipal, wsCaracas, application.RecordMovementInput{
		ItemID: asset.ID, LocationID: locA.ID, MovementKind: domain.MovementCycleCountAdjustment, QtyDelta: 1,
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("direct cycle_count_adjustment by inventory_use: got %v, want ErrForbidden", err)
	}

	// Seed cycle_count, restock_order, and external_scan_session to verify RecordTx FK persistence and RBAC.
	ccID := mustV7(t)
	roID := mustV7(t)
	sessID := mustV7(t)
	rfidTokID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.cycle_counts (id, workspace_id, location_id, abc_scope, status, started_by_user_id)
		VALUES ($1, $2, $3, 'all', 'in_progress', $4)
	`, ccID, wsCaracas, locA.ID, memberUseOnly); err != nil {
		t.Fatalf("seed cycle_count: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.restock_orders (id, workspace_id, status, blind_receiving, created_by_user_id)
		VALUES ($1, $2, 'sent', true, $3)
	`, roID, wsCaracas, ownerID); err != nil {
		t.Fatalf("seed restock_order: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'RFID Reader', 'mgz_it_rfid1', $3, ARRAY['rfid:ingest']::text[], 'active', $4)
	`, rfidTokID, wsCaracas, strings.Repeat("b", 64), ownerID); err != nil {
		t.Fatalf("seed rfid integration token: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.external_scan_sessions
			(id, workspace_id, source_app, reader_id, capture_method, direction, location_id, raw_tag_count, deduplicated_count, unknown_tag_count, status, integration_token_id, operation_id, captured_at, processed_at)
		VALUES ($1, $2, 'handheld', 'rdr-1', 'rfid_uhf', 'in', $3, 1, 1, 0, 'received', $4, $5, $6, $6)
	`, sessID, wsCaracas, locA.ID, rfidTokID, mustV7(t), fixedNow); err != nil {
		t.Fatalf("seed scan session: %v", err)
	}

	err = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		resCC, _, err := movSvc.RecordTx(ctx, tx, usePrincipal, wsCaracas, application.RecordMovementInput{
			ItemID: asset.ID, LocationID: locA.ID, MovementKind: domain.MovementCycleCountAdjustment,
			QtyDelta: 2, CycleCountID: &ccID,
		}, false)
		if err != nil {
			return fmt.Errorf("RecordTx with CycleCountID: %w", err)
		}
		if resCC.Movements[0].CycleCountID == nil || *resCC.Movements[0].CycleCountID != ccID {
			t.Fatalf("expected CycleCountID=%s, got %+v", ccID, resCC.Movements[0].CycleCountID)
		}

		resRO, _, err := movSvc.RecordTx(ctx, tx, usePrincipal, wsCaracas, application.RecordMovementInput{
			ItemID: asset.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
			QtyDelta: 3, RestockOrderID: &roID,
		}, false)
		if err != nil {
			return fmt.Errorf("RecordTx with RestockOrderID: %w", err)
		}
		if resRO.Movements[0].RestockOrderID == nil || *resRO.Movements[0].RestockOrderID != roID {
			t.Fatalf("expected RestockOrderID=%s, got %+v", roID, resRO.Movements[0].RestockOrderID)
		}

		rfidPrincipal := authdomain.Principal{
			Kind:               authdomain.PrincipalIntegrationToken,
			IntegrationTokenID: rfidTokID,
			WorkspaceID:        wsCaracas,
			Scopes:             []string{"rfid:ingest"},
		}
		resRFID, _, err := movSvc.RecordTx(ctx, tx, rfidPrincipal, wsCaracas, application.RecordMovementInput{
			ItemID: asset.ID, LocationID: locA.ID, MovementKind: domain.MovementPurchaseIn,
			CaptureMethod: domain.CaptureMethodRFIDUHF, QtyDelta: 1, RFIDTagID: &otherTagID, ScanSessionID: &sessID,
		}, false)
		if err != nil {
			return fmt.Errorf("RecordTx with ScanSessionID + rfid:ingest: %w", err)
		}
		if resRFID.Movements[0].ScanSessionID == nil || *resRFID.Movements[0].ScanSessionID != sessID {
			t.Fatalf("expected ScanSessionID=%s, got %+v", sessID, resRFID.Movements[0].ScanSessionID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Phase 2 RecordTx checks: %v", err)
	}
}
