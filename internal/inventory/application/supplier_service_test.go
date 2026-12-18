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

func TestSupplierServiceUniquenessPaginationAndVersioning(t *testing.T) {
	pool, ctx := openInvTestPool(t)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	svc := application.NewSupplierService(pool, repository.NewPostgresRepository(), auditRepo, wsSvc)
	now := time.Date(2026, 12, 18, 4, 30, 0, 0, time.UTC)
	svc.WithClock(func() time.Time { return now })

	managerID := mustV7(t)
	readerID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)
	cleanupInventoryTestRows(t, pool, []uuid.UUID{ws1, ws2}, []uuid.UUID{managerID, readerID})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name)
		VALUES ($1, 'sup-mgr-svc@magatzem.test', 'Sup Manager'),
		       ($2, 'sup-rdr-svc@magatzem.test', 'Sup Reader')
	`, managerID, readerID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS Sup 1', 'UTC', 'USD'), ($2, 'WS Sup 2', 'UTC', 'EUR')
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

	caller := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: managerID}
	reader := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: readerID}

	// Live RBAC inside application service rejects unauthorized reader on Create.
	if _, err := svc.Create(ctx, reader, ws1, application.CreateSupplierInput{Name: "Denied"}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("reader Create supplier: got %v, want ErrForbidden", err)
	}
	if _, err := svc.List(ctx, reader, ws2, application.ListSuppliersInput{}); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("cross-workspace List supplier: got %v, want ErrForbidden", err)
	}

	lead := 5
	phoneCode := "+58"
	phone := "412-5550101"
	email := "ventas@norte.test"
	sup1, err := svc.Create(ctx, caller, ws1, application.CreateSupplierInput{
		Name:            "Distribuidora Norte",
		PhoneCode:       &phoneCode,
		Phone:           &phone,
		Email:           &email,
		AvgLeadTimeDays: &lead,
	})
	if err != nil {
		t.Fatalf("create supplier 1: %v", err)
	}
	if sup1.Version != 1 || sup1.Status != domain.StatusActive {
		t.Fatalf("unexpected supplier 1: %+v", sup1)
	}

	// Normalized case-insensitive duplicate name in same workspace is rejected; allowed in ws2.
	if _, err := svc.Create(ctx, caller, ws1, application.CreateSupplierInput{
		Name: "  distribuidora NORTE  ",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("duplicate supplier name: got %v, want ErrValidation", err)
	}
	if _, err := svc.Create(ctx, caller, ws2, application.CreateSupplierInput{
		Name: "Distribuidora Norte",
	}); err != nil {
		t.Fatalf("same supplier name in ws2 should succeed: %v", err)
	}

	// Special SQL wildcard characters in search query (q) are escaped literally.
	if _, err := svc.Create(ctx, caller, ws1, application.CreateSupplierInput{
		Name: "Insumos 100%_Especiales",
	}); err != nil {
		t.Fatalf("create wildcard supplier: %v", err)
	}
	searchRes, err := svc.List(ctx, reader, ws1, application.ListSuppliersInput{Query: "100%_", Page: 1, Limit: 50})
	if err != nil {
		t.Fatalf("search wildcard supplier: %v", err)
	}
	if searchRes.Total != 1 || len(searchRes.Items) != 1 || searchRes.Items[0].Name != "Insumos 100%_Especiales" {
		t.Fatalf("unexpected wildcard search result: %+v", searchRes)
	}

	// Pagination validation (limit > 200 and page > 1_000_000 rejected).
	if _, err := svc.List(ctx, reader, ws1, application.ListSuppliersInput{Page: 1, Limit: 201}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("limit > 200 should fail, got %v", err)
	}
	if _, err := svc.List(ctx, reader, ws1, application.ListSuppliersInput{Page: 1_000_001, Limit: 10}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("page > maxPage should fail, got %v", err)
	}

	// Empty PATCH and invalid email rejected.
	if _, err := svc.Update(ctx, caller, ws1, sup1.ID, application.UpdateSupplierInput{
		ExpectedVersion: 1,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty supplier PATCH: got %v, want ErrValidation", err)
	}
	badEmail := "@"
	if _, err := svc.Create(ctx, caller, ws1, application.CreateSupplierInput{
		Name:  "Bad Email Sup",
		Email: &badEmail,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("invalid email should fail, got %v", err)
	}

	// Update clears nullable fields, increments version, and rejects stale expectedVersion.
	inactive := domain.StatusInactive
	updated, err := svc.Update(ctx, caller, ws1, sup1.ID, application.UpdateSupplierInput{
		ExpectedVersion: 1,
		Email:           domain.Optional[string]{Set: true, Value: nil},
		AvgLeadTimeDays: domain.Optional[int]{Set: true, Value: nil},
		Status:          domain.Optional[domain.RecordStatus]{Set: true, Value: &inactive},
	})
	if err != nil {
		t.Fatalf("update supplier: %v", err)
	}
	if updated.Version != 2 || updated.Email != nil || updated.AvgLeadTimeDays != nil || updated.Status != domain.StatusInactive {
		t.Fatalf("unexpected updated supplier: %+v", updated)
	}

	if _, err := svc.Update(ctx, caller, ws1, sup1.ID, application.UpdateSupplierInput{
		ExpectedVersion: 1,
		Notes:           domain.Optional[string]{Set: true, Value: nil},
	}); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale supplier update: got %v, want ErrVersionConflict", err)
	}

	var syncCount, auditCount int
	if err := pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM magatzem.sync_change_log WHERE workspace_id = $1 AND audience = 'inventory' AND entity_type = 'supplier'),
			(SELECT COUNT(*) FROM magatzem.audit_events WHERE workspace_id = $1 AND entity_type = 'supplier')
	`, ws1).Scan(&syncCount, &auditCount); err != nil {
		t.Fatalf("count sync/audit rows: %v", err)
	}
	if syncCount != 3 || auditCount != 3 {
		t.Fatalf("expected 3 sync and 3 audit rows for ws1, got sync=%d audit=%d", syncCount, auditCount)
	}
}
