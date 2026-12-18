package application_test

import (
	"errors"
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
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
	rfidrepo "github.com/odiseo0/magatzem-api/internal/rfid/repository"
	syncapp "github.com/odiseo0/magatzem-api/internal/sync/application"
	syncdomain "github.com/odiseo0/magatzem-api/internal/sync/domain"
	syncrepo "github.com/odiseo0/magatzem-api/internal/sync/repository"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("new uuidv7: %v", err)
	}
	return id
}

func TestSnapshotAndChangesReads(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 10)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	irepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, irepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, irepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, irepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, irepo, auditRepo, wsSvc)

	srepo := syncrepo.NewPostgresRepository()
	readSvc := syncapp.NewReadService(pool, srepo, wsSvc)

	fixedNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	locSvc.WithClock(func() time.Time { return fixedNow })
	supSvc.WithClock(func() time.Time { return fixedNow })
	itemSvc.WithClock(func() time.Time { return fixedNow })
	movSvc.WithClock(func() time.Time { return fixedNow })
	readSvc.WithClock(func() time.Time { return fixedNow })

	ownerID := mustV7(t)
	memberID := mustV7(t)
	outsiderID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'sync-owner@magatzem.test', 'Sync Owner'),
		       ($2, 'sync-member@magatzem.test', 'Sync Member'),
		       ($3, 'sync-outsider@magatzem.test', 'Sync Outsider')
	`, ownerID, memberID, outsiderID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Sync WS1', 'America/Caracas', 'USD'),
		       ($2, 'Sync WS2', 'UTC', 'EUR')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none'),
			($6, $7, $8, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), ws1, ownerID, mustV7(t), memberID, mustV7(t), ws2, outsiderID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	member := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: memberID}
	outsider := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: outsiderID}

	loc, err := locSvc.Create(ctx, owner, ws1, invapp.CreateLocationInput{
		Name: "Rack 1", Code: "R-01", LocationType: invdomain.LocationTypeRack,
	})
	if err != nil {
		t.Fatalf("create loc: %v", err)
	}
	sup, err := supSvc.Create(ctx, owner, ws1, invapp.CreateSupplierInput{
		Name: "MedSupply",
	})
	if err != nil {
		t.Fatalf("create supplier: %v", err)
	}
	itemRes, err := itemSvc.Create(ctx, owner, ws1, invapp.CreateItemInput{
		Name:                "Guantes",
		ItemKind:            invdomain.ItemKindExpirableConsumable,
		Category:            "EPP",
		BaseUnit:            invdomain.BaseUnitBox,
		PreferredSupplierID: &sup.ID,
		DefaultLocationID:   &loc.ID,
		UOMs: []invapp.ItemUOMWriteInput{
			{UOMCode: "CASE10", UOMLabel: "Caja x10", FactorToBase: 10, UsageRole: invdomain.UOMUsageRolePurchase},
		},
	})
	if err != nil {
		t.Fatalf("create item: %v", err)
	}
	batchCode := "LOT-001"
	expDate := "2026-12-25"
	if _, err := movSvc.Record(ctx, owner, ws1, invapp.RecordMovementInput{
		ItemID:        itemRes.ID,
		LocationID:    loc.ID,
		MovementKind:  invdomain.MovementPurchaseIn,
		CaptureMethod: invdomain.CaptureMethodManual,
		QtyDelta:      15,
		BatchCode:     &batchCode,
		ExpiresAt:     &expDate,
	}); err != nil {
		t.Fatalf("record movement: %v", err)
	}

	// Snapshot in ws1 as member.
	snap, err := readSvc.Snapshot(ctx, member, ws1)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.Cursor <= 0 {
		t.Fatalf("expected snapshot cursor > 0, got %d", snap.Cursor)
	}
	if snap.Workspace.WorkspaceID != ws1 || snap.Workspace.Role != "member" {
		t.Fatalf("unexpected workspace context: %+v", snap.Workspace)
	}
	if len(snap.Locations) != 1 || len(snap.Suppliers) != 1 || len(snap.Items) != 1 || len(snap.ItemUOMs) != 1 || len(snap.StockBalances) != 1 || len(snap.Batches) != 1 {
		t.Fatalf("unexpected snapshot counts: locs=%d sups=%d items=%d uoms=%d bal=%d batches=%d",
			len(snap.Locations), len(snap.Suppliers), len(snap.Items), len(snap.ItemUOMs), len(snap.StockBalances), len(snap.Batches))
	}
	if snap.Batches[0].ExpiryBand != invdomain.ExpiryBandExpiring30d {
		t.Fatalf("expected batch ExpiryBand=%s, got %s", invdomain.ExpiryBandExpiring30d, snap.Batches[0].ExpiryBand)
	}

	// Empty ws2 snapshot should serialize non-nil slices and cursor=0.
	ws2Snap, err := readSvc.Snapshot(ctx, outsider, ws2)
	if err != nil {
		t.Fatalf("ws2 Snapshot: %v", err)
	}
	if ws2Snap.Cursor != 0 || ws2Snap.Items == nil || ws2Snap.Locations == nil || ws2Snap.Batches == nil {
		t.Fatalf("expected empty non-nil slices and cursor 0 in ws2, got %+v", ws2Snap)
	}

	// Cross-workspace isolation.
	if _, err := readSvc.Snapshot(ctx, outsider, ws1); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("cross-workspace Snapshot got %v, want ErrForbidden", err)
	}
	if _, err := readSvc.Changes(ctx, outsider, ws1, syncapp.ListChangesInput{Cursor: 0}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("cross-workspace Changes got %v, want ErrForbidden", err)
	}

	// Apply 3 inventory mutations + 1 member permission update after snapshotCursor.
	if _, err := locSvc.Create(ctx, owner, ws1, invapp.CreateLocationInput{
		Name: "Rack 2", Code: "R-02", LocationType: invdomain.LocationTypeRack,
	}); err != nil {
		t.Fatalf("create loc2: %v", err)
	}
	if _, err := supSvc.Create(ctx, owner, ws1, invapp.CreateSupplierInput{
		Name: "BioLabs",
	}); err != nil {
		t.Fatalf("create sup2: %v", err)
	}
	if _, err := movSvc.Record(ctx, owner, ws1, invapp.RecordMovementInput{
		ItemID:        itemRes.ID,
		LocationID:    loc.ID,
		MovementKind:  invdomain.MovementUsageOut,
		CaptureMethod: invdomain.CaptureMethodManual,
		QtyDelta:      -3,
	}); err != nil {
		t.Fatalf("record usage_out: %v", err)
	}
	if _, err := wsSvc.UpdateMemberPermissions(ctx, owner, ws1, memberID, wsdomain.Permissions{
		InventoryRead:   wsdomain.PermissionGranted,
		InventoryUse:    wsdomain.PermissionGranted,
		InventoryManage: wsdomain.PermissionNone,
		AnalyticsRead:   wsdomain.PermissionNone,
	}, nil); err != nil {
		t.Fatalf("update member permissions: %v", err)
	}

	// Member cannot filter audience=members and does not receive members audience in unfiltered feed.
	if _, err := readSvc.Changes(ctx, member, ws1, syncapp.ListChangesInput{
		Cursor: snap.Cursor, Audience: syncdomain.AudienceMembers,
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("member audience=members got %v, want ErrForbidden", err)
	}

	// Pagination for member (should see inventory changes only).
	page1, err := readSvc.Changes(ctx, member, ws1, syncapp.ListChangesInput{
		Cursor: snap.Cursor, Limit: 2,
	})
	if err != nil {
		t.Fatalf("Changes page 1: %v", err)
	}
	if !page1.HasMore || len(page1.Changes) != 2 || page1.Changes[0].Seq >= page1.Changes[1].Seq {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	page2, err := readSvc.Changes(ctx, member, ws1, syncapp.ListChangesInput{
		Cursor: page1.NextCursor, Limit: 10,
	})
	if err != nil {
		t.Fatalf("Changes page 2: %v", err)
	}
	if page2.HasMore || len(page2.Changes) == 0 {
		t.Fatalf("unexpected page2: hasMore=%v len=%d", page2.HasMore, len(page2.Changes))
	}
	for _, ch := range append(page1.Changes, page2.Changes...) {
		if ch.Audience != syncdomain.AudienceInventory {
			t.Fatalf("member received non-inventory audience %q", ch.Audience)
		}
	}

	// Owner sees members audience change too.
	ownerChanges, err := readSvc.Changes(ctx, owner, ws1, syncapp.ListChangesInput{
		Cursor: snap.Cursor, Audience: syncdomain.AudienceMembers, Limit: 10,
	})
	if err != nil {
		t.Fatalf("owner Changes members: %v", err)
	}
	if len(ownerChanges.Changes) != 1 || ownerChanges.Changes[0].EntityType != "workspace_member" {
		t.Fatalf("expected 1 workspace_member change for owner, got %+v", ownerChanges.Changes)
	}
}

func TestReadServiceSnapshot13EntitiesAndRequiresSnapshot(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 12)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	irepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, irepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, irepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, irepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, irepo, auditRepo, wsSvc)
	incSvc := invapp.NewIncidentService(pool, irepo, auditRepo, wsSvc)
	ccSvc := invapp.NewCycleCountService(pool, irepo, movSvc, auditRepo, wsSvc)
	restockSvc := invapp.NewRestockService(pool, irepo, movSvc, incSvc, auditRepo, wsSvc)
	rfidSvc := rfidapp.NewService(pool, rfidrepo.NewPostgresRepository(), auditRepo, wsSvc)
	readSvc := syncapp.NewReadService(pool, syncrepo.NewPostgresRepository(), wsSvc)

	fixedNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for _, fn := range []func(func() time.Time){
		locSvc.WithClock, supSvc.WithClock, itemSvc.WithClock, movSvc.WithClock,
		incSvc.WithClock, ccSvc.WithClock, restockSvc.WithClock, rfidSvc.WithClock, readSvc.WithClock,
	} {
		fn(func() time.Time { return fixedNow })
	}

	ownerID := mustV7(t)
	wsID := mustV7(t)
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name) VALUES ($1, 'snap13@magatzem.test', 'Snap 13')`, ownerID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency) VALUES ($1, 'Snap 13 WS', 'UTC', 'USD')`, wsID); err != nil {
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

	loc, err := locSvc.Create(ctx, owner, wsID, invapp.CreateLocationInput{Name: "Rack 13", Code: "R-13", LocationType: invdomain.LocationTypeRack})
	if err != nil {
		t.Fatalf("create loc: %v", err)
	}
	sup, err := supSvc.Create(ctx, owner, wsID, invapp.CreateSupplierInput{Name: "Sup 13"})
	if err != nil {
		t.Fatalf("create sup: %v", err)
	}
	item, err := itemSvc.Create(ctx, owner, wsID, invapp.CreateItemInput{
		Name: "Serum", ItemKind: invdomain.ItemKindExpirableConsumable, Category: "Med", BaseUnit: invdomain.BaseUnitBottle,
		PreferredSupplierID: &sup.ID, DefaultLocationID: &loc.ID,
		UOMs: []invapp.ItemUOMWriteInput{{UOMCode: "BOX10", UOMLabel: "Box 10", FactorToBase: 10, UsageRole: invdomain.UOMUsageRolePurchase}},
	})
	if err != nil {
		t.Fatalf("create item: %v", err)
	}

	// Old movement (> 90 days ago) should be excluded from Snapshot().Movements.
	oldTime := fixedNow.AddDate(0, 0, -120)
	bCode := "LOT-13"
	expDate := "2028-01-01"
	if _, err := movSvc.Record(ctx, owner, wsID, invapp.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 5,
		BatchCode: &bCode, ExpiresAt: &expDate, OccurredAt: &oldTime,
	}); err != nil {
		t.Fatalf("old movement: %v", err)
	}
	// Recent movement (within 90 days) should be included.
	if _, err := movSvc.Record(ctx, owner, wsID, invapp.RecordMovementInput{
		ItemID: item.ID, LocationID: loc.ID, MovementKind: invdomain.MovementUsageOut, QtyDelta: -1,
	}); err != nil {
		t.Fatalf("recent movement: %v", err)
	}

	if _, err := rfidSvc.Create(ctx, owner, wsID, rfidapp.CreateTagInput{
		EPC: "E280SNAP13", TagType: rfiddomain.TagTypeUHF, TargetType: rfiddomain.TargetItemUnit, ItemID: &item.ID,
	}); err != nil {
		t.Fatalf("create rfid tag: %v", err)
	}
	if _, err := restockSvc.Create(ctx, owner, wsID, invapp.CreateRestockOrderInput{
		SupplierID: &sup.ID,
		Items:      []invapp.RestockOrderItemInput{{ItemID: item.ID, RequestedQty: 5}},
	}); err != nil {
		t.Fatalf("create restock order: %v", err)
	}
	cc, err := ccSvc.Start(ctx, owner, wsID, invapp.StartCycleCountInput{LocationID: &loc.ID})
	if err != nil {
		t.Fatalf("start cycle count: %v", err)
	}
	if _, err := incSvc.Create(ctx, owner, wsID, invapp.CreateIncidentInput{
		IncidentType: invdomain.IncidentDamaged, ItemID: &item.ID, LocationID: &loc.ID,
	}); err != nil {
		t.Fatalf("create incident: %v", err)
	}
	_ = cc

	snap, err := readSvc.Snapshot(ctx, owner, wsID)
	if err != nil {
		t.Fatalf("Snapshot 13: %v", err)
	}
	if len(snap.Locations) != 1 || len(snap.Suppliers) != 1 || len(snap.Items) != 1 || len(snap.ItemUOMs) != 1 ||
		len(snap.StockBalances) != 1 || len(snap.Batches) != 1 || len(snap.RFIDTags) != 1 || len(snap.Movements) != 1 ||
		len(snap.RestockOrders) != 1 || len(snap.RestockOrderItems) != 1 || len(snap.CycleCounts) != 1 || len(snap.Incidents) != 1 {
		t.Fatalf("unexpected 13-entity counts: locs=%d sups=%d items=%d uoms=%d bal=%d batches=%d rfid=%d movs=%d ro=%d roi=%d cc=%d inc=%d",
			len(snap.Locations), len(snap.Suppliers), len(snap.Items), len(snap.ItemUOMs),
			len(snap.StockBalances), len(snap.Batches), len(snap.RFIDTags), len(snap.Movements),
			len(snap.RestockOrders), len(snap.RestockOrderItems), len(snap.CycleCounts), len(snap.Incidents))
	}

	// Cursor > maxSeq returns requiresSnapshot=true cleanly.
	staleCh, err := readSvc.Changes(ctx, owner, wsID, syncapp.ListChangesInput{Cursor: snap.Cursor + 999, Limit: 50})
	if err != nil {
		t.Fatalf("stale Changes: %v", err)
	}
	if !staleCh.RequiresSnapshot || staleCh.NextCursor != snap.Cursor || len(staleCh.Changes) != 0 {
		t.Fatalf("expected requiresSnapshot=true with nextCursor=%d, got %+v", snap.Cursor, staleCh)
	}

	latest, err := readSvc.LatestCursor(ctx, owner, wsID)
	if err != nil || latest != snap.Cursor {
		t.Fatalf("LatestCursor=%d err=%v, want %d", latest, err, snap.Cursor)
	}

	// Non-owner bounds never leak owner-only members sync_change_log seq numbers.
	readerID := mustV7(t)
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name) VALUES ($1, 'snap13r@magatzem.test', 'Reader 13')`, readerID); err != nil {
		t.Fatalf("seed reader: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), wsID, readerID); err != nil {
		t.Fatalf("seed reader member: %v", err)
	}
	if _, err := wsSvc.UpdateMemberPermissions(ctx, owner, wsID, readerID, wsdomain.Permissions{
		InventoryRead:   wsdomain.PermissionGranted,
		InventoryUse:    wsdomain.PermissionNone,
		InventoryManage: wsdomain.PermissionNone,
		AnalyticsRead:   wsdomain.PermissionNone,
	}, nil); err != nil {
		t.Fatalf("UpdateMemberPermissions (members audience seq bump): %v", err)
	}
	ownerMax, err := readSvc.LatestCursor(ctx, owner, wsID)
	if err != nil || ownerMax <= snap.Cursor {
		t.Fatalf("expected owner LatestCursor > %d after members change, got %d (err=%v)", snap.Cursor, ownerMax, err)
	}
	reader := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: readerID}
	readerStale, err := readSvc.Changes(ctx, reader, wsID, syncapp.ListChangesInput{Cursor: ownerMax, Limit: 50})
	if err != nil {
		t.Fatalf("reader stale Changes: %v", err)
	}
	if !readerStale.RequiresSnapshot || readerStale.NextCursor != snap.Cursor {
		t.Fatalf("reader stale Changes leaked members seq or missed requiresSnapshot: got nextCursor=%d requiresSnapshot=%v (want %d, true)", readerStale.NextCursor, readerStale.RequiresSnapshot, snap.Cursor)
	}
}
