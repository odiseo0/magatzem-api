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
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/workspaces/application"
	"github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	"github.com/odiseo0/magatzem-api/internal/workspaces/repository"
	"github.com/odiseo0/magatzem-api/migrations"
)

func openWorkspaceTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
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

func TestWorkspacesRBACPermissionsTokensAndAudit(t *testing.T) {
	pool, ctx := openWorkspaceTestPool(t)
	svc := application.NewService(pool, repository.NewPostgresRepository(), auditrepo.NewPostgresRepository())
	now := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	svc.WithClock(func() time.Time { return now })

	ownerID := mustV7(t)
	memberID := mustV7(t)
	outsiderID := mustV7(t)
	disabledID := mustV7(t)
	zeroHumanID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		wsList := []uuid.UUID{ws1, ws2}
		userList := []uuid.UUID{ownerID, memberID, outsiderID, disabledID, zeroHumanID}
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.audit_events WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.sync_change_log WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.integration_tokens WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspace_members WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspaces WHERE id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.users WHERE id = ANY($1)`, userList)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, password_hash, full_name, status)
		VALUES ($1, 'owner-ws@magatzem.test', 'h', 'Owner', 'active'),
		       ($2, 'member-ws@magatzem.test', 'h', 'Member', 'active'),
		       ($3, 'outsider-ws@magatzem.test', 'h', 'Outsider', 'active'),
		       ($4, 'disabled-ws@magatzem.test', 'h', 'Disabled', 'disabled')
	`, ownerID, memberID, outsiderID, disabledID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Almacen Uno', 'America/Caracas', 'USD'),
		       ($2, 'Almacen Dos', 'UTC', 'EUR')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none'),
			($6, $2, $7, 'member', 'granted', 'granted', 'none', 'none'),
			($8, $9, $10, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), ws1, ownerID, mustV7(t), memberID, mustV7(t), disabledID, mustV7(t), ws2, outsiderID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	ownerP := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	memberP := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: memberID}
	outsiderP := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: outsiderID}

	// 1. Live authorization & cross-workspace isolation.
	if _, err := svc.Authorize(ctx, outsiderP, ws1, domain.AccessRequirement{HumanPermission: domain.PermInventoryRead}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("outsider cross-workspace: got %v, want ErrForbidden", err)
	}
	if _, err := svc.Authorize(ctx, memberP, ws1, domain.AccessRequirement{HumanPermission: domain.PermInventoryUse}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("member missing inventory_use: got %v, want ErrForbidden", err)
	}
	if _, err := svc.ListMembers(ctx, memberP, ws1); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("member ListMembers: got %v, want ErrForbidden", err)
	}

	// 2. Owner grants inventory_use to member; version increments, sync_change_log + audit_events written.
	expectedVer := 1
	updated, err := svc.UpdateMemberPermissions(ctx, ownerP, ws1, memberID, domain.Permissions{
		InventoryRead:   domain.PermissionGranted,
		InventoryUse:    domain.PermissionGranted,
		InventoryManage: domain.PermissionNone,
		AnalyticsRead:   domain.PermissionNone,
	}, &expectedVer)
	if err != nil {
		t.Fatalf("UpdateMemberPermissions: %v", err)
	}
	if updated.Version != 2 || !updated.Permissions.Has(domain.PermInventoryUse) {
		t.Fatalf("unexpected updated member: %+v", updated)
	}
	if _, err := svc.Authorize(ctx, memberP, ws1, domain.AccessRequirement{HumanPermission: domain.PermInventoryUse}); err != nil {
		t.Fatalf("member should now have inventory_use: %v", err)
	}

	// Stale expectedVersion returns ErrVersionConflict.
	if _, err := svc.UpdateMemberPermissions(ctx, ownerP, ws1, memberID, domain.Permissions{
		InventoryRead:   domain.PermissionGranted,
		InventoryUse:    domain.PermissionNone,
		InventoryManage: domain.PermissionNone,
		AnalyticsRead:   domain.PermissionNone,
	}, &expectedVer); !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("stale version: got %v, want ErrVersionConflict", err)
	}

	// Reducing permissions (inventory_use granted -> none) immediately denies live Authorize and records permissionsReduced=true.
	ver2 := updated.Version
	reducedMember, err := svc.UpdateMemberPermissions(ctx, ownerP, ws1, memberID, domain.Permissions{
		InventoryRead:   domain.PermissionGranted,
		InventoryUse:    domain.PermissionNone,
		InventoryManage: domain.PermissionNone,
		AnalyticsRead:   domain.PermissionNone,
	}, &ver2)
	if err != nil {
		t.Fatalf("reduce permissions: %v", err)
	}
	if _, err := svc.Authorize(ctx, memberP, ws1, domain.AccessRequirement{HumanPermission: domain.PermInventoryUse}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("member reduced permission should immediately deny Authorize: got %v, want ErrForbidden", err)
	}
	var auditPermReduced bool
	if err := pool.QueryRow(ctx, `
		SELECT (metadata_json->>'permissionsReduced')::boolean
		FROM magatzem.audit_events
		WHERE workspace_id = $1 AND entity_id = $2
		ORDER BY id DESC LIMIT 1
	`, ws1, reducedMember.ID).Scan(&auditPermReduced); err != nil || !auditPermReduced {
		t.Fatalf("expected audit permissionsReduced=true, got (%v, %v)", auditPermReduced, err)
	}

	// Inactive (disabled) user permissions cannot be modified.
	if _, err := svc.UpdateMemberPermissions(ctx, ownerP, ws1, disabledID, domain.Permissions{
		InventoryRead:   domain.PermissionGranted,
		InventoryUse:    domain.PermissionNone,
		InventoryManage: domain.PermissionNone,
		AnalyticsRead:   domain.PermissionNone,
	}, nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("disabled user permission update: got %v, want ErrValidation", err)
	}

	// Owner cannot be downgraded below all-granted.
	if _, err := svc.UpdateMemberPermissions(ctx, ownerP, ws1, ownerID, domain.Permissions{
		InventoryRead:   domain.PermissionGranted,
		InventoryUse:    domain.PermissionNone,
		InventoryManage: domain.PermissionGranted,
		AnalyticsRead:   domain.PermissionGranted,
	}, nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("owner downgrade: got %v, want ErrValidation", err)
	}

	// Verify sync_change_log audience='members' and audit_events recorded.
	var syncAudience string
	if err := pool.QueryRow(ctx, `
		SELECT audience FROM magatzem.sync_change_log
		WHERE workspace_id = $1 AND entity_type = 'workspace_member' AND entity_id = $2
	`, ws1, updated.ID).Scan(&syncAudience); err != nil || syncAudience != "members" {
		t.Fatalf("sync_change_log = (%q, %v), want audience=members", syncAudience, err)
	}

	// 3. Create, list, authorize, cross-workspace reject, and immediately revoke integration_token.
	createdTok, err := svc.CreateIntegrationToken(ctx, ownerP, ws1, "Portal UHF", []string{"rfid:ingest", "inventory:read", "rfid:ingest"}, nil)
	if err != nil {
		t.Fatalf("CreateIntegrationToken: %v", err)
	}
	if createdTok.Token == "" || len(createdTok.Scopes) != 2 {
		t.Fatalf("unexpected created token: %+v", createdTok)
	}

	var storedHash string
	if err := pool.QueryRow(ctx, `SELECT token_hash FROM magatzem.integration_tokens WHERE id = $1`, createdTok.ID).Scan(&storedHash); err != nil {
		t.Fatalf("query stored hash: %v", err)
	}
	if storedHash != authdomain.SHA256Hex(createdTok.Token) {
		t.Fatal("stored token_hash does not match SHA-256 of returned plaintext token")
	}

	tokP := authdomain.Principal{
		Kind:               authdomain.PrincipalIntegrationToken,
		IntegrationTokenID: createdTok.ID,
		WorkspaceID:        ws1,
		Scopes:             createdTok.Scopes,
	}
	tokWsCtx, err := svc.Authorize(ctx, tokP, ws1, domain.AccessRequirement{IntegrationScope: domain.ScopeRFIDIngest})
	if err != nil {
		t.Fatalf("integration token should authorize rfid:ingest: %v", err)
	}
	if tokWsCtx.Name != "Almacen Uno" || tokWsCtx.TimeZone != "America/Caracas" || tokWsCtx.DefaultCurrency != "USD" || tokWsCtx.Status != "active" {
		t.Fatalf("expected full WorkspaceContext for integration token, got %+v", tokWsCtx)
	}
	if _, err := svc.Authorize(ctx, tokP, ws2, domain.AccessRequirement{IntegrationScope: domain.ScopeRFIDIngest}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("integration token cross-workspace: got %v, want ErrForbidden", err)
	}
	if _, err := svc.Authorize(ctx, tokP, ws1, domain.AccessRequirement{OwnerOnly: true}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("integration token OwnerOnly: got %v, want ErrForbidden", err)
	}

	// Revoking token from ws2 (cross-workspace) returns ErrNotFound.
	if err := svc.RevokeIntegrationToken(ctx, outsiderP, ws2, createdTok.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-workspace revoke: got %v, want ErrNotFound", err)
	}

	// Revoking from ws1 succeeds, is idempotent, and immediately blocks Authorize.
	if err := svc.RevokeIntegrationToken(ctx, ownerP, ws1, createdTok.ID); err != nil {
		t.Fatalf("RevokeIntegrationToken: %v", err)
	}
	if err := svc.RevokeIntegrationToken(ctx, ownerP, ws1, createdTok.ID); err != nil {
		t.Fatalf("idempotent RevokeIntegrationToken: %v", err)
	}
	if _, err := svc.Authorize(ctx, tokP, ws1, domain.AccessRequirement{IntegrationScope: domain.ScopeRFIDIngest}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("revoked token Authorize: got %v, want ErrForbidden", err)
	}

	// Zero-permission active human member must NOT satisfy integration-only branches in AnyOf.
	if _, err := pool.Exec(ctx, `INSERT INTO magatzem.users (id, email, full_name) VALUES ($1, $2, 'Zero Perms')`, zeroHumanID, "zero-"+zeroHumanID.String()+"@magatzem.test"); err != nil {
		t.Fatalf("seed zero-perm user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'member', 'none', 'none', 'none', 'none')
	`, mustV7(t), ws1, zeroHumanID); err != nil {
		t.Fatalf("seed zero-perm member: %v", err)
	}
	zeroP := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: zeroHumanID}
	if _, err := svc.Authorize(ctx, zeroP, ws1, domain.AccessRequirement{
		AnyOf: []domain.AccessRequirement{
			{HumanPermission: domain.PermInventoryRead, IntegrationScope: domain.ScopeInventoryRead},
			{IntegrationScope: domain.ScopeRFIDIngest},
		},
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("zero-perm human satisfied integration-only branch: got %v, want ErrForbidden", err)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM magatzem.audit_events WHERE workspace_id = $1`, ws1).Scan(&auditCount); err != nil {
		t.Fatalf("count audit_events: %v", err)
	}
	if auditCount != 4 {
		t.Fatalf("audit_events count = %d, want 4", auditCount)
	}
}
