package application_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

type stubAuthForInv struct {
	tokens map[string]authdomain.Principal
}

func (s stubAuthForInv) AuthenticateBearer(_ context.Context, rawToken string) (authdomain.Principal, error) {
	p, ok := s.tokens[rawToken]
	if !ok {
		return authdomain.Principal{}, authdomain.ErrInvalidToken
	}
	return p, nil
}

func TestAlertSummaryAndTemplateIdempotency(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	svc := application.NewAlertTemplateService(pool, repo, auditRepo, wsSvc)
	movSvc := application.NewMovementService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)

	// 2026-12-18 02:00 UTC -> 2026-12-17 in America/Caracas (UTC-4).
	fixedNow := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	svc.WithClock(func() time.Time { return fixedNow })
	movSvc.WithClock(func() time.Time { return fixedNow })

	ownerID := mustV7(t)
	readerID := mustV7(t)
	wsID := mustV7(t)
	otherWS := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-tpl-owner', 'tpl-owner@magatzem.test', NULL, 'Owner', 'active'),
			($2, 'https://auth.test/', 'sub-tpl-read', 'tpl-read@magatzem.test', NULL, 'Reader', 'active')
	`, ownerID, readerID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Caracas WS', 'America/Caracas', 'USD'), ($2, 'Other WS', 'UTC', 'USD')
	`, wsID, otherWS); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $3, $4, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($2, $3, $5, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), mustV7(t), wsID, ownerID, readerID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	reader := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: readerID}

	// Reader cannot apply starter template (403).
	if _, err := svc.ApplyTemplate(ctx, reader, wsID, "hardware_store"); !errors.Is(err, wsdomain.ErrForbidden) {
		t.Fatalf("reader ApplyTemplate err = %v, want ErrForbidden", err)
	}

	// Unknown profile returns 400 VALIDATION_ERROR.
	if _, err := svc.ApplyTemplate(ctx, owner, wsID, "invalid_profile"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("invalid profile err = %v, want ErrValidation", err)
	}

	// First application seeds location + 3 items + 1 UOM.
	res1, err := svc.ApplyTemplate(ctx, owner, wsID, "hardware_store")
	if err != nil {
		t.Fatalf("first ApplyTemplate: %v", err)
	}
	if !res1.DefaultLocationCreated || res1.ItemsCreated != 3 || res1.ItemsSkipped != 0 || res1.UOMsCreated != 1 {
		t.Fatalf("unexpected first apply result: %+v", res1)
	}

	// Second application is strictly idempotent.
	res2, err := svc.ApplyTemplate(ctx, owner, wsID, "hardware_store")
	if err != nil {
		t.Fatalf("second ApplyTemplate: %v", err)
	}
	if res2.DefaultLocationCreated || res2.ItemsCreated != 0 || res2.ItemsSkipped != 3 || res2.UOMsCreated != 0 {
		t.Fatalf("unexpected second apply result (not idempotent): %+v", res2)
	}

	// Verify sync_change_log emitted location, item, and item_uom upserts.
	var sclCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM magatzem.sync_change_log
		WHERE workspace_id = $1 AND entity_type IN ('location', 'item', 'item_uom')
	`, wsID).Scan(&sclCount); err != nil {
		t.Fatalf("count sync_change_log: %v", err)
	}
	if sclCount != 5 { // 1 location + 3 items + 1 uom
		t.Fatalf("sync_change_log count = %d, want 5", sclCount)
	}

	// Seed stock/batches/incidents/sync_operation_receipts for GetAlertsSummary.
	roleRes := domain.LocationRoleReserve
	loc, err := locSvc.Create(ctx, owner, wsID, application.CreateLocationInput{
		Name: "Bodega B", Code: "B-01", LocationType: domain.LocationTypeZone, LocationRole: &roleRes,
	})
	if err != nil {
		t.Fatalf("CreateLocation: %v", err)
	}
	// Make 1 item low stock (qty 2 <= min_stock 8) and 1 expirable item with 1 expired batch + 1 expiring30d batch.
	var consumableID, expItemID uuid.UUID
	for _, it := range res1.Items {
		if it.ItemKind == domain.ItemKindConsumable {
			consumableID = it.ID
		} else if it.ItemKind == domain.ItemKindExpirableConsumable {
			expItemID = it.ID
		}
	}
	if _, err := movSvc.Record(ctx, owner, wsID, application.RecordMovementInput{
		ItemID: consumableID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 2,
	}); err != nil {
		t.Fatalf("seed low stock movement: %v", err)
	}
	// Note: localToday in Caracas is 2026-12-17.
	expPast := "2026-12-16"
	expSoon := "2027-01-10" // within 30d of 2026-12-17
	codePast := "LOT-PAST"
	codeSoon := "LOT-SOON"
	// Direct batch seed for expired + purchase_in for soon batch (since Record rejects inserting already-expired batch via purchase_in).
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
		VALUES ($1, $2, $3, $4, $5, $6::date, 3, 'active')
	`, mustV7(t), wsID, expItemID, loc.ID, codePast, expPast); err != nil {
		t.Fatalf("seed expired batch: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.stock_balances (workspace_id, item_id, location_id, qty_on_hand)
		VALUES ($1, $2, $3, 3)
	`, wsID, expItemID, loc.ID); err != nil {
		t.Fatalf("seed stock balance for expired batch: %v", err)
	}
	if _, err := movSvc.Record(ctx, owner, wsID, application.RecordMovementInput{
		ItemID: expItemID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 2, BatchCode: &codeSoon, ExpiresAt: &expSoon,
	}); err != nil {
		t.Fatalf("seed expiring30d batch: %v", err)
	}
	// Seed 1 extra out-of-stock active item (plus the reusable_asset from template = 2 out of stock).
	if _, err := itemSvc.Create(ctx, owner, wsID, application.CreateItemInput{
		Name: "Extra OOS", ItemKind: domain.ItemKindConsumable, Category: "Test", BaseUnit: domain.BaseUnitUnit, MinStock: 3, ParLevel: 10,
	}); err != nil {
		t.Fatalf("CreateItem extra OOS: %v", err)
	}

	// Seed 1 open incident, 1 resolved incident, 1 unresolved conflict, 1 resolved conflict.
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.incidents (id, workspace_id, incident_type, status, actor_user_id)
		VALUES
			($1, $3, 'damaged', 'open', $4),
			($2, $3, 'damaged', 'resolved', $4)
	`, mustV7(t), mustV7(t), wsID, ownerID); err != nil {
		t.Fatalf("seed incidents: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.sync_operation_receipts
			(workspace_id, operation_id, action, status, error_code, response_json, resolved_at, resolution_kind, resolved_by_user_id)
		VALUES
			($1, $2, 'RecordMovement', 'conflict', 'INSUFFICIENT_STOCK', '{}'::jsonb, NULL, NULL, NULL),
			($1, $3, 'RecordMovement', 'rejected', 'VALIDATION_ERROR', '{}'::jsonb, $4, 'discard', $5)
	`, wsID, mustV7(t), mustV7(t), fixedNow, ownerID); err != nil {
		t.Fatalf("seed sync receipts: %v", err)
	}

	// Verify HTTP endpoints GET /v1/alerts/summary and POST /v1/templates/{profile}/apply.
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(stubAuthForInv{
		tokens: map[string]authdomain.Principal{
			"tok-read": reader,
		},
	}, logger)
	mux := http.NewServeMux()
	invhttp.NewAlertTemplateHandler(svc, authMw, wsSvc, logger).RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/v1/alerts/summary", nil)
	req.Header.Set("Authorization", "Bearer tok-read")
	req.Header.Set("X-Workspace-Id", wsID.String())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/alerts/summary status=%d body=%s", rec.Code, rec.Body.String())
	}

	summary, err := svc.GetAlertsSummary(ctx, reader, wsID)
	if err != nil {
		t.Fatalf("GetAlertsSummary: %v", err)
	}
	// Items: consumable (qty 2 <= 8 -> lowStock), expirable (qty 5 > 4 -> ok), reusable_asset (qty 0 -> outOfStock), Extra OOS (qty 0 -> outOfStock).
	if summary.OutOfStockCount != 2 || summary.LowStockCount != 1 ||
		summary.ExpiredCount != 1 || summary.Expiring30dCount != 1 ||
		summary.OpenIncidentsCount != 1 || summary.PendingReviewCount != 1 {
		t.Fatalf("unexpected AlertsSummary: %+v", summary)
	}
}
