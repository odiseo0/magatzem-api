package application_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func TestItemServiceCatalogMultiUOMLookupAndDetail(t *testing.T) {
	pool, ctx := openInvTestPool(t)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	supSvc := application.NewSupplierService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)

	now := time.Date(2026, 12, 18, 5, 0, 0, 0, time.UTC)
	locSvc.WithClock(func() time.Time { return now })
	supSvc.WithClock(func() time.Time { return now })
	itemSvc.WithClock(func() time.Time { return now })

	managerID := mustV7(t)
	readerID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)
	cleanupInventoryTestRows(t, pool, []uuid.UUID{ws1, ws2}, []uuid.UUID{managerID, readerID})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'item-mgr@magatzem.test', 'Item Manager'),
		       ($2, 'item-rdr@magatzem.test', 'Item Reader')
	`, managerID, readerID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS Items 1', 'America/Caracas', 'USD'),
		       ($2, 'WS Items 2', 'UTC', 'EUR')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'member', 'granted', 'granted', 'granted', 'none'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none'),
			($6, $7, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), ws1, managerID, mustV7(t), readerID, mustV7(t), ws2); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	pendingMedia := mustV7(t)
	readyMedia := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.media_assets
			(id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, status, created_by_user_id)
		VALUES
			($1, $2, 'magatzem-media', 'workspaces/test/pending.webp', 'item_photo', 'image/webp', 1024, 'pending_upload', $3),
			($4, $2, 'magatzem-media', 'workspaces/test/ready.webp', 'item_photo', 'image/webp', 2048, 'ready', $3)
	`, pendingMedia, ws1, managerID, readyMedia); err != nil {
		t.Fatalf("seed media_assets: %v", err)
	}

	mgr := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: managerID}
	rdr := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: readerID}

	loc, err := locSvc.Create(ctx, mgr, ws1, application.CreateLocationInput{
		Name: "Estante A", Code: "EST-A", LocationType: domain.LocationTypeRack,
	})
	if err != nil {
		t.Fatalf("create location: %v", err)
	}
	sup, err := supSvc.Create(ctx, mgr, ws1, application.CreateSupplierInput{
		Name: "FarmaLab",
	})
	if err != nil {
		t.Fatalf("create supplier: %v", err)
	}

	// 1. Reader cannot create item; pending media is rejected with ErrMediaNotConfirmed; asset field on consumable rejected.
	if _, err := itemSvc.Create(ctx, rdr, ws1, application.CreateItemInput{
		Name: "Guantes", ItemKind: domain.ItemKindConsumable, Category: "PPE", BaseUnit: domain.BaseUnitBox,
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("reader create item: got %v, want ErrForbidden", err)
	}
	if _, err := itemSvc.Create(ctx, mgr, ws1, application.CreateItemInput{
		Name: "Guantes", ItemKind: domain.ItemKindConsumable, Category: "PPE", BaseUnit: domain.BaseUnitBox,
		PhotoMediaID: &pendingMedia,
	}); !errors.Is(err, domain.ErrMediaNotConfirmed) {
		t.Fatalf("pending photoMediaId: got %v, want ErrMediaNotConfirmed", err)
	}
	assetOp := domain.AssetStatusOperational
	if _, err := itemSvc.Create(ctx, mgr, ws1, application.CreateItemInput{
		Name: "Guantes", ItemKind: domain.ItemKindConsumable, Category: "PPE", BaseUnit: domain.BaseUnitBox,
		AssetStatus: &assetOp,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("assetStatus on consumable: got %v, want ErrValidation", err)
	}

	// 2. Create expirable_consumable with Multi-UOM (box = 12 units), exact money, supplier, location, and ready media.
	sku := "MED-AMOX-500"
	itemBC := "7501000000011"
	uomBC := "7501000000127"
	cost := "14.50"
	price := "22.00"
	curr := "USD"
	created, err := itemSvc.Create(ctx, mgr, ws1, application.CreateItemInput{
		SKU:                 &sku,
		Barcode:             &itemBC,
		Name:                "Amoxicilina 500mg",
		PhotoMediaID:        &readyMedia,
		ItemKind:            domain.ItemKindExpirableConsumable,
		Category:            "Antibioticos",
		CustomAttributes:    map[string]any{"temp": "ambient", "rx": true},
		BaseUnit:            domain.BaseUnitUnit,
		MinStock:            10,
		ParLevel:            50,
		SafetyStockDays:     5,
		PreferredSupplierID: &sup.ID,
		DefaultLocationID:   &loc.ID,
		LastUnitCost:        &cost,
		LastSalePrice:       &price,
		Currency:            &curr,
		UOMs: []application.ItemUOMWriteInput{
			{
				UOMCode:      "BOX12",
				UOMLabel:     "Caja x 12",
				FactorToBase: 12,
				Barcode:      &uomBC,
				UsageRole:    domain.UOMUsageRolePurchase,
			},
		},
	})
	if err != nil {
		t.Fatalf("create item: %v", err)
	}
	if created.Version != 1 || len(created.UOMs) != 1 || created.UOMs[0].FactorToBase != 12 {
		t.Fatalf("unexpected created item: %+v", created)
	}

	// 3. Lookup by item barcode, UOM barcode, and item qrToken; ws2 gets ErrNotFound.
	resItemBC, err := itemSvc.Lookup(ctx, rdr, ws1, itemBC, "")
	if err != nil || resItemBC.MatchedBy != "item_barcode" || resItemBC.FactorToBase != 1 || resItemBC.MatchedUOM != nil {
		t.Fatalf("lookup item barcode: (%+v, %v)", resItemBC, err)
	}
	resUOMBC, err := itemSvc.Lookup(ctx, rdr, ws1, uomBC, "")
	if err != nil || resUOMBC.MatchedBy != "uom_barcode" || resUOMBC.FactorToBase != 12 || resUOMBC.MatchedUOM == nil || resUOMBC.MatchedUOM.UOMCode != "BOX12" {
		t.Fatalf("lookup uom barcode: (%+v, %v)", resUOMBC, err)
	}
	resQR, err := itemSvc.Lookup(ctx, rdr, ws1, "", created.QRToken)
	if err != nil || resQR.MatchedBy != "item_qr_token" || resQR.Item.ID != created.ID {
		t.Fatalf("lookup item qrToken: (%+v, %v)", resQR, err)
	}
	if _, err := itemSvc.Lookup(ctx, mgr, ws2, uomBC, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-workspace lookup: got %v, want ErrNotFound", err)
	}

	// 4. Seed balance and batch to verify GetDetail expiryBand & List alertStatus filters.
	batchID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.stock_balances (workspace_id, item_id, location_id, qty_on_hand)
		VALUES ($1, $2, $3, 8)
	`, ws1, created.ID, loc.ID); err != nil {
		t.Fatalf("seed balance: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
		VALUES ($1, $2, $3, $4, 'LOT-A', '2026-12-30', 8, 'active')
	`, batchID, ws1, created.ID, loc.ID); err != nil {
		t.Fatalf("seed batch: %v", err)
	}

	detail, err := itemSvc.GetDetail(ctx, rdr, ws1, created.ID)
	if err != nil {
		t.Fatalf("GetDetail: %v", err)
	}
	if detail.TotalQtyOnHand != 8 || detail.AlertStatus != domain.ItemAlertLowStock || len(detail.Batches) != 1 || detail.Batches[0].ExpiryBand != domain.ExpiryBandExpiring30d {
		t.Fatalf("unexpected GetDetail: %+v", detail)
	}
	if _, err := itemSvc.GetDetail(ctx, mgr, ws2, created.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-workspace GetDetail: got %v, want ErrNotFound", err)
	}

	// List filtering by alertStatus=low_stock and UOM barcode text search.
	lowAlert := domain.ItemAlertLowStock
	listRes, err := itemSvc.List(ctx, rdr, ws1, application.ListItemsInput{
		Query:       uomBC,
		AlertStatus: &lowAlert,
		LocationID:  &loc.ID,
	})
	if err != nil || listRes.Total != 1 || len(listRes.Items) != 1 || listRes.Items[0].AlertStatus != domain.ItemAlertLowStock {
		t.Fatalf("unexpected List result: (%+v, %v)", listRes, err)
	}

	// 5. Update rejects changing itemKind when batches exist; reconciles UOMs and enforces expectedVersion.
	newKind := domain.ItemKindConsumable
	if _, err := itemSvc.Update(ctx, mgr, ws1, created.ID, application.UpdateItemInput{
		ExpectedVersion: 1,
		ItemKind:        domain.Optional[domain.ItemKind]{Set: true, Value: &newKind},
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation changing itemKind with batches, got %v", err)
	}

	packBC := "7501000000240"
	uomsPatch := []application.ItemUOMWriteInput{
		{
			ID:           &created.UOMs[0].ID,
			UOMCode:      "BOX12",
			UOMLabel:     "Caja x 12 Actualizada",
			FactorToBase: 12,
			Barcode:      &uomBC,
			UsageRole:    domain.UOMUsageRolePurchase,
		},
		{
			UOMCode:      "CASE24",
			UOMLabel:     "Master x 24",
			FactorToBase: 24,
			Barcode:      &packBC,
			UsageRole:    domain.UOMUsageRoleStorage,
		},
	}
	newName := "Amoxicilina Forte 500mg"
	updated, err := itemSvc.Update(ctx, mgr, ws1, created.ID, application.UpdateItemInput{
		ExpectedVersion: 1,
		Name:            domain.Optional[string]{Set: true, Value: &newName},
		UOMs:            domain.Optional[[]application.ItemUOMWriteInput]{Set: true, Value: &uomsPatch},
	})
	if err != nil {
		t.Fatalf("update item: %v", err)
	}
	if updated.Version != 2 || updated.Name != newName || len(updated.UOMs) != 2 || updated.UOMs[0].Version != 2 {
		t.Fatalf("unexpected updated item: %+v", updated)
	}

	// Stale expectedVersion -> ErrVersionConflict.
	if _, err := itemSvc.Update(ctx, mgr, ws1, created.ID, application.UpdateItemInput{
		ExpectedVersion: 1,
		Name:            domain.Optional[string]{Set: true, Value: &newName},
	}); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale update: got %v, want ErrVersionConflict", err)
	}

	// Duplicate uoms.id rejected; swapping uomCode & barcode between 2 UOMs succeeds; item seq < item_uom seq.
	dupID := updated.UOMs[0].ID
	dupSlice := []application.ItemUOMWriteInput{
		{ID: &dupID, UOMCode: "A", UOMLabel: "A", FactorToBase: 2, UsageRole: domain.UOMUsageRolePurchase},
		{ID: &dupID, UOMCode: "B", UOMLabel: "B", FactorToBase: 4, UsageRole: domain.UOMUsageRoleStorage},
	}
	if _, err := itemSvc.Update(ctx, mgr, ws1, created.ID, application.UpdateItemInput{
		ExpectedVersion: 2,
		UOMs:            domain.Optional[[]application.ItemUOMWriteInput]{Set: true, Value: &dupSlice},
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("duplicate uoms.id: got %v, want ErrValidation", err)
	}

	swapSlice := []application.ItemUOMWriteInput{
		{ID: &updated.UOMs[0].ID, UOMCode: "CASE24", UOMLabel: "Swapped 1", FactorToBase: 12, Barcode: &packBC, UsageRole: domain.UOMUsageRolePurchase},
		{ID: &updated.UOMs[1].ID, UOMCode: "BOX12", UOMLabel: "Swapped 2", FactorToBase: 24, Barcode: &uomBC, UsageRole: domain.UOMUsageRoleStorage},
	}
	swapped, err := itemSvc.Update(ctx, mgr, ws1, created.ID, application.UpdateItemInput{
		ExpectedVersion: 2,
		UOMs:            domain.Optional[[]application.ItemUOMWriteInput]{Set: true, Value: &swapSlice},
	})
	if err != nil {
		t.Fatalf("swap uomCode and barcode: %v", err)
	}
	if swapped.Version != 3 || swapped.UOMs[0].Version != 3 || swapped.UOMs[1].Version != 2 {
		t.Fatalf("unexpected swapped UOM versions: %+v", swapped.UOMs)
	}

	var lastItemSeq, lastUOMSeq int64
	if err := pool.QueryRow(ctx, `
		SELECT
			(SELECT MAX(seq) FROM magatzem.sync_change_log WHERE workspace_id = $1 AND entity_type = 'item'),
			(SELECT MAX(seq) FROM magatzem.sync_change_log WHERE workspace_id = $1 AND entity_type = 'item_uom')
	`, ws1).Scan(&lastItemSeq, &lastUOMSeq); err != nil {
		t.Fatalf("check last sync seqs: %v", err)
	}
	if lastItemSeq >= lastUOMSeq {
		t.Fatalf("expected parent item sync_change_log seq (%d) < child item_uom seq (%d)", lastItemSeq, lastUOMSeq)
	}

	// Verify sync_change_log and audit_events recorded atomically.
	var syncCount, auditCount int
	if err := pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM magatzem.sync_change_log WHERE workspace_id = $1 AND entity_type IN ('item', 'item_uom')),
			(SELECT COUNT(*) FROM magatzem.audit_events WHERE workspace_id = $1 AND entity_type = 'item' AND entity_id = $2)
	`, ws1, created.ID).Scan(&syncCount, &auditCount); err != nil {
		t.Fatalf("check sync & audit counts: %v", err)
	}
	if syncCount != 8 || auditCount != 3 {
		t.Fatalf("expected syncCount=8 (3 item + 5 item_uom) and auditCount=3, got sync=%d audit=%d", syncCount, auditCount)
	}

	// Regression: adding a brand-new UOM claiming a code/barcode vacated by an existing UOM in the same PATCH must succeed.
	// swapped currently has: UOMs[0]={ID:id0, CODE:"CASE24", BC:packBC}, UOMs[1]={ID:id1, CODE:"BOX12", BC:uomBC}.
	reclaimedSlice := []application.ItemUOMWriteInput{
		{UOMCode: "CASE24", UOMLabel: "Reclaimed Case", FactorToBase: 6, Barcode: &packBC, UsageRole: domain.UOMUsageRolePurchase},
		{ID: &swapped.UOMs[0].ID, UOMCode: "PALLET48", UOMLabel: "Moved Existing", FactorToBase: 48, UsageRole: domain.UOMUsageRoleStorage},
		{ID: &swapped.UOMs[1].ID, UOMCode: "BOX12", UOMLabel: "Kept", FactorToBase: 24, Barcode: &uomBC, UsageRole: domain.UOMUsageRoleStorage},
	}
	reclaimed, err := itemSvc.Update(ctx, mgr, ws1, created.ID, application.UpdateItemInput{
		ExpectedVersion: 3,
		UOMs:            domain.Optional[[]application.ItemUOMWriteInput]{Set: true, Value: &reclaimedSlice},
	})
	if err != nil {
		t.Fatalf("reclaim vacated code/barcode by new UOM failed: %v", err)
	}
	if reclaimed.Version != 4 || len(reclaimed.UOMs) != 3 {
		t.Fatalf("unexpected reclaimed item version=%d uoms=%d", reclaimed.Version, len(reclaimed.UOMs))
	}

	// Regression T04: fallback CheckMediaReady rejects ready media whose purpose is not item_photo.
	importMediaID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.media_assets
			(id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, status, created_by_user_id, confirmed_at)
		VALUES ($1, $2, 'bkt', 'k-imp-wrong-purpose', 'import_file', 'text/csv', 64, 'ready', $3, $4)
	`, importMediaID, ws1, managerID, now); err != nil {
		t.Fatalf("seed import_file media_asset: %v", err)
	}
	if _, err := itemSvc.Create(ctx, mgr, ws1, application.CreateItemInput{
		Name:         "Wrong Purpose Item",
		PhotoMediaID: &importMediaID,
		ItemKind:     domain.ItemKindConsumable,
		Category:     "General",
		BaseUnit:     domain.BaseUnitUnit,
	}); !errors.Is(err, domain.ErrMediaNotConfirmed) {
		t.Fatalf("Create item with import_file photoMediaId err = %v, want ErrMediaNotConfirmed", err)
	}
}
