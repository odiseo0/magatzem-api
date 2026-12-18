package application_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
	"github.com/odiseo0/magatzem-api/migrations"
)

func openInvTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	cfg, err := config.LoadDatabase()
	if err != nil {
		t.Fatalf("LoadDatabase: %v", err)
	}

	bootCtx, cancelBoot := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelBoot()

	pool, err := db.NewPool(bootCtx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)
	dbtest.HoldSharedDBLock(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return pool, ctx
}

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func cleanupInventoryTestRows(t *testing.T, pool *pgxpool.Pool, wsIDs, userIDs []uuid.UUID) {
	t.Helper()
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.rfid_tags WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.batches WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.stock_balances WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.item_uoms WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.items WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.media_assets WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `UPDATE magatzem.locations SET parent_id = NULL WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.locations WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.suppliers WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.audit_events WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.sync_change_log WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.integration_tokens WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspace_members WHERE workspace_id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspaces WHERE id = ANY($1)`, wsIDs)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.users WHERE id = ANY($1)`, userIDs)
	})
}

func TestLocationServiceHierarchyLookupAndVersioning(t *testing.T) {
	pool, ctx := openInvTestPool(t)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	svc := application.NewLocationService(pool, repository.NewPostgresRepository(), auditRepo, wsSvc)
	now := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	svc.WithClock(func() time.Time { return now })

	managerID := mustV7(t)
	readerID := mustV7(t)
	outsiderID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)
	cleanupInventoryTestRows(t, pool, []uuid.UUID{ws1, ws2}, []uuid.UUID{managerID, readerID, outsiderID})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'loc-mgr-svc@magatzem.test', 'Loc Manager'),
		       ($2, 'loc-rdr-svc@magatzem.test', 'Loc Reader'),
		       ($3, 'loc-out-svc@magatzem.test', 'Loc Outsider')
	`, managerID, readerID, outsiderID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS Loc 1', 'America/Caracas', 'USD'), ($2, 'WS Loc 2', 'UTC', 'EUR')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'member', 'granted', 'granted', 'granted', 'none'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none'),
			($6, $7, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($8, $7, $9, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), ws1, managerID, mustV7(t), readerID, mustV7(t), ws2, mustV7(t), outsiderID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	caller := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: managerID}
	reader := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: readerID}
	outsider := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: outsiderID}

	// Live RBAC inside application service rejects unauthorized callers directly.
	if _, err := svc.Create(ctx, reader, ws1, application.CreateLocationInput{
		Name: "Denied", Code: "DENY-1", LocationType: domain.LocationTypeWarehouse,
	}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("reader Create: got %v, want ErrForbidden", err)
	}
	if _, err := svc.List(ctx, outsider, ws1, application.ListLocationsInput{}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("outsider List: got %v, want ErrForbidden", err)
	}
	if _, err := svc.Lookup(ctx, outsider, ws1, "loc_any", ""); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("outsider Lookup: got %v, want ErrForbidden", err)
	}

	// 1. Create warehouse (with client-provided UUIDv7 ID) -> zone -> bin hierarchy.
	whID := mustV7(t)
	wh, err := svc.Create(ctx, caller, ws1, application.CreateLocationInput{
		ID:           &whID,
		Name:         "Almacen Central",
		Code:         "WH-01",
		LocationType: domain.LocationTypeWarehouse,
	})
	if err != nil {
		t.Fatalf("create warehouse: %v", err)
	}
	if wh.ID != whID || wh.Version != 1 || wh.LocationRole != domain.LocationRoleReserve || wh.QRToken == "" {
		t.Fatalf("unexpected warehouse defaults: %+v", wh)
	}

	// Duplicate client ID and duplicate qrToken are rejected cleanly.
	if _, err := svc.Create(ctx, caller, ws1, application.CreateLocationInput{
		ID: &whID, Name: "Dup ID", Code: "WH-99", LocationType: domain.LocationTypeWarehouse,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("duplicate client id: got %v, want ErrValidation", err)
	}
	dupQR := wh.QRToken
	if _, err := svc.Create(ctx, caller, ws1, application.CreateLocationInput{
		Name: "Dup QR", Code: "WH-98", LocationType: domain.LocationTypeWarehouse, QRToken: &dupQR,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("duplicate qrToken: got %v, want ErrValidation", err)
	}

	zoneRole := domain.LocationRolePickFace
	zoneEPC := "e280loc001"
	mapX := "10.5"
	zone, err := svc.Create(ctx, caller, ws1, application.CreateLocationInput{
		ParentID:     &wh.ID,
		Name:         "Zona Fria",
		Code:         "ZN-01",
		LocationType: domain.LocationTypeZone,
		LocationRole: &zoneRole,
		RFIDEPC:      &zoneEPC,
		MapX:         &mapX,
	})
	if err != nil {
		t.Fatalf("create zone: %v", err)
	}
	if zone.RFIDEPC == nil || *zone.RFIDEPC != "E280LOC001" || zone.MapX == nil || *zone.MapX != "10.50" {
		t.Fatalf("unexpected normalized zone: %+v", zone)
	}

	bin, err := svc.Create(ctx, caller, ws1, application.CreateLocationInput{
		ParentID:     &zone.ID,
		Name:         "Bin 01",
		Code:         "BIN-01",
		LocationType: domain.LocationTypeBin,
	})
	if err != nil {
		t.Fatalf("create bin: %v", err)
	}

	// 2. Duplicate code (case-insensitive) and duplicate RFID EPC are rejected; cross-workspace parentId rejected.
	if _, err := svc.Create(ctx, caller, ws1, application.CreateLocationInput{
		Name: "Dup", Code: " wh-01 ", LocationType: domain.LocationTypeWarehouse,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("duplicate code: got %v, want ErrValidation", err)
	}
	dupEPC := "E280LOC001"
	if _, err := svc.Create(ctx, caller, ws1, application.CreateLocationInput{
		Name: "Dup EPC", Code: "WH-02", LocationType: domain.LocationTypeWarehouse, RFIDEPC: &dupEPC,
	}); !errors.Is(err, domain.ErrDuplicateEPC) {
		t.Fatalf("duplicate rfidEpc: got %v, want ErrDuplicateEPC", err)
	}
	if _, err := svc.Create(ctx, caller, ws2, application.CreateLocationInput{
		ParentID: &wh.ID, Name: "Cross", Code: "WH-01", LocationType: domain.LocationTypeZone,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("cross-workspace parentId: got %v, want ErrValidation", err)
	}

	// 3. Tree view, pagination overflow guard, and lookup (including case-insensitive EPC and rfid_tags fallback).
	if _, err := svc.List(ctx, reader, ws1, application.ListLocationsInput{Page: 1_000_001}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("page > maxPage: got %v, want ErrValidation", err)
	}

	treeRes, err := svc.List(ctx, reader, ws1, application.ListLocationsInput{TreeView: true})
	if err != nil {
		t.Fatalf("List tree: %v", err)
	}
	if treeRes.Total != 3 || len(treeRes.Tree) != 1 || len(treeRes.Tree[0].Children) != 1 || len(treeRes.Tree[0].Children[0].Children) != 1 {
		t.Fatalf("unexpected tree structure: %+v", treeRes)
	}

	byQR, err := svc.Lookup(ctx, reader, ws1, wh.QRToken, "")
	if err != nil || byQR.ID != wh.ID {
		t.Fatalf("Lookup by qrToken: got (%+v, %v)", byQR, err)
	}
	if _, err := svc.Lookup(ctx, caller, ws2, wh.QRToken, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-workspace lookup: got %v, want ErrNotFound", err)
	}
	byEPC, err := svc.Lookup(ctx, reader, ws1, "", " e280loc001 ")
	if err != nil || byEPC.ID != zone.ID {
		t.Fatalf("Lookup by rfidEpc: got (%+v, %v)", byEPC, err)
	}

	tagID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, location_id, status)
		VALUES ($1, $2, 'E280TAGLOC99', 'nfc', 'location', $3, 'active')
	`, tagID, ws1, bin.ID); err != nil {
		t.Fatalf("seed location rfid tag: %v", err)
	}
	byTag, err := svc.Lookup(ctx, reader, ws1, "", "e280tagloc99")
	if err != nil || byTag.ID != bin.ID {
		t.Fatalf("Lookup by rfid_tags: got (%+v, %v)", byTag, err)
	}

	// 4. Empty PATCH, cycle prevention, valid reparenting & root promotion, optimistic locking, and sync/audit.
	if _, err := svc.Update(ctx, caller, ws1, wh.ID, application.UpdateLocationInput{
		ExpectedVersion: 1,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty PATCH: got %v, want ErrValidation", err)
	}

	if _, err := svc.Update(ctx, caller, ws1, wh.ID, application.UpdateLocationInput{
		ExpectedVersion: 1,
		ParentID:        domain.Optional[uuid.UUID]{Set: true, Value: &bin.ID},
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("cycle reparenting should fail with ErrValidation, got %v", err)
	}

	// Promote bin to root (parentId: nil) then reparent bin under wh directly.
	binRoot, err := svc.Update(ctx, caller, ws1, bin.ID, application.UpdateLocationInput{
		ExpectedVersion: 1,
		ParentID:        domain.Optional[uuid.UUID]{Set: true, Value: nil},
	})
	if err != nil || binRoot.ParentID != nil || binRoot.Version != 2 {
		t.Fatalf("promote bin to root: got (%+v, %v)", binRoot, err)
	}
	binReparented, err := svc.Update(ctx, caller, ws1, bin.ID, application.UpdateLocationInput{
		ExpectedVersion: 2,
		ParentID:        domain.Optional[uuid.UUID]{Set: true, Value: &wh.ID},
	})
	if err != nil || binReparented.ParentID == nil || *binReparented.ParentID != wh.ID || binReparented.Version != 3 {
		t.Fatalf("reparent bin under wh: got (%+v, %v)", binReparented, err)
	}

	newName := "Almacen Norte"
	updated, err := svc.Update(ctx, caller, ws1, wh.ID, application.UpdateLocationInput{
		ExpectedVersion: 1,
		Name:            domain.Optional[string]{Set: true, Value: &newName},
	})
	if err != nil {
		t.Fatalf("Update location: %v", err)
	}
	if updated.Version != 2 || updated.Name != newName {
		t.Fatalf("unexpected updated location: %+v", updated)
	}

	if _, err := svc.Update(ctx, caller, ws1, wh.ID, application.UpdateLocationInput{
		ExpectedVersion: 1,
		Name:            domain.Optional[string]{Set: true, Value: &newName},
	}); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale expectedVersion: got %v, want ErrVersionConflict", err)
	}

	var syncCount, auditCount int
	if err := pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM magatzem.sync_change_log WHERE workspace_id = $1 AND audience = 'inventory' AND entity_type = 'location'),
			(SELECT COUNT(*) FROM magatzem.audit_events WHERE workspace_id = $1 AND entity_type = 'location')
	`, ws1).Scan(&syncCount, &auditCount); err != nil {
		t.Fatalf("count sync/audit rows: %v", err)
	}
	if syncCount != 6 || auditCount != 6 {
		t.Fatalf("expected 6 sync and 6 audit rows for ws1, got sync=%d audit=%d", syncCount, auditCount)
	}
}
