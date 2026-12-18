package application_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func TestCycleCountServiceAndExpirablePositiveBlock(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)
	movSvc := application.NewMovementService(pool, repo, auditRepo, wsSvc)
	ccSvc := application.NewCycleCountService(pool, repo, movSvc, auditRepo, wsSvc)

	fixedNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	movSvc.WithClock(func() time.Time { return fixedNow })
	ccSvc.WithClock(func() time.Time { return fixedNow })

	wsID := mustV7(t)
	ownerID := mustV7(t)
	useID := mustV7(t)
	tokID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-cc-own', 'cc-own@magatzem.test', NULL, 'Owner', 'active'),
			($2, 'https://auth.test/', 'sub-cc-use', 'cc-use@magatzem.test', NULL, 'Use Only', 'active')
	`, ownerID, useID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'CC WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $3, $4, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($2, $3, $5, 'member', 'granted', 'granted', 'none', 'none')
	`, mustV7(t), mustV7(t), wsID, ownerID, useID); err != nil {
		t.Fatalf("seed members: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'Token', 'mgz_it_cc001', $3, ARRAY['inventory:use', 'inventory:manage']::text[], 'active', $4)
	`, tokID, wsID, strings.Repeat("c", 64), ownerID); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	owner := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	useOnly := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: useID}
	itPrincipal := authdomain.Principal{
		Kind: authdomain.PrincipalIntegrationToken, IntegrationTokenID: tokID,
		WorkspaceID: wsID, Scopes: []string{"inventory:use", "inventory:manage"},
	}

	rolePF := domain.LocationRolePickFace
	loc, err := locSvc.Create(ctx, owner, wsID, application.CreateLocationInput{
		Name: "Zona A", Code: "Z-A", LocationType: domain.LocationTypeZone, LocationRole: &rolePF,
	})
	if err != nil {
		t.Fatalf("CreateLocation: %v", err)
	}
	consItem, err := itemSvc.Create(ctx, owner, wsID, application.CreateItemInput{
		Name: "Tornillos", ItemKind: domain.ItemKindConsumable, Category: "Ferretería", BaseUnit: domain.BaseUnitBox,
	})
	if err != nil {
		t.Fatalf("CreateItem cons: %v", err)
	}
	expItem, err := itemSvc.Create(ctx, owner, wsID, application.CreateItemInput{
		Name: "Reactivo", ItemKind: domain.ItemKindExpirableConsumable, Category: "Lab", BaseUnit: domain.BaseUnitBottle,
	})
	if err != nil {
		t.Fatalf("CreateItem exp: %v", err)
	}

	// Seed stock: consItem=3, expItem=5.
	if _, err := movSvc.Record(ctx, owner, wsID, application.RecordMovementInput{
		ItemID: consItem.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 3,
	}); err != nil {
		t.Fatalf("seed cons stock: %v", err)
	}
	batchCode := "L-2027"
	expDate := "2027-06-30"
	if _, err := movSvc.Record(ctx, owner, wsID, application.RecordMovementInput{
		ItemID: expItem.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn,
		QtyDelta: 5, BatchCode: &batchCode, ExpiresAt: &expDate,
	}); err != nil {
		t.Fatalf("seed exp stock: %v", err)
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(stubAuthForInv{
		tokens: map[string]authdomain.Principal{"tok-use": useOnly, "tok-it": itPrincipal},
	}, logger)
	mux := http.NewServeMux()
	invhttp.NewCycleCountHandler(ccSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	doReq := func(path, tok string, body any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Workspace-Id", wsID.String())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Integration token rejected with 403 FORBIDDEN_PERMISSION.
	if rec := doReq("/v1/cycle-counts", "tok-it", map[string]any{"locationId": loc.ID.String()}); rec.Code != http.StatusForbidden {
		t.Fatalf("integration token start cycle count status=%d body=%s, want 403", rec.Code, rec.Body.String())
	}

	// 2. Member with only inventory_use starts and submits cycle count:
	//    consItem 3 -> 5 (+2 adjusted), expItem 5 -> 4 (-1 FEFO adjusted).
	cc1ID := mustV7(t)
	cc1OpID := mustV7(t)
	recStart1 := doReq("/v1/cycle-counts", "tok-use", map[string]any{
		"id":         cc1ID.String(),
		"locationId": loc.ID.String(),
		"abcScope":   "all",
	})
	if recStart1.Code != http.StatusCreated {
		t.Fatalf("start cycle count 1 status=%d body=%s, want 201", recStart1.Code, recStart1.Body.String())
	}

	sub1Body := map[string]any{
		"operationId": cc1OpID.String(),
		"lines": []map[string]any{
			{"itemId": consItem.ID.String(), "countedQty": 5},
			{"itemId": expItem.ID.String(), "countedQty": 4},
		},
	}
	recSub1 := doReq("/v1/cycle-counts/"+cc1ID.String()+"/submit", "tok-use", sub1Body)
	if recSub1.Code != http.StatusOK {
		t.Fatalf("submit cycle count 1 status=%d body=%s, want 200", recSub1.Code, recSub1.Body.String())
	}
	if recSub1.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("unexpected Idempotent-Replayed header on initial submit: %q", recSub1.Header().Get("Idempotent-Replayed"))
	}
	var res1 domain.CycleCountWithLines
	if err := json.NewDecoder(recSub1.Body).Decode(&res1); err != nil {
		t.Fatalf("decode submit 1: %v", err)
	}
	if res1.Status != domain.CycleCountCompleted || len(res1.Lines) != 2 || len(res1.Movements) != 2 {
		t.Fatalf("unexpected cycle count 1 result: %+v", res1)
	}
	for _, m := range res1.Movements {
		if m.CycleCountID == nil || *m.CycleCountID != cc1ID {
			t.Fatalf("movement missing cycleCountId: %+v", m)
		}
	}

	// Idempotent replay with same operationId -> 200 OK + Idempotent-Replayed: true and same movements.
	recSub1Replay := doReq("/v1/cycle-counts/"+cc1ID.String()+"/submit", "tok-use", sub1Body)
	if recSub1Replay.Code != http.StatusOK || recSub1Replay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay cycle count 1 status=%d header=%q body=%s, want 200 Idempotent-Replayed=true", recSub1Replay.Code, recSub1Replay.Header().Get("Idempotent-Replayed"), recSub1Replay.Body.String())
	}
	var res1Replay domain.CycleCountWithLines
	if err := json.NewDecoder(recSub1Replay.Body).Decode(&res1Replay); err != nil {
		t.Fatalf("decode replay submit 1: %v", err)
	}
	if len(res1Replay.Movements) != 2 || res1Replay.Movements[0].ID != res1.Movements[0].ID {
		t.Fatalf("replay produced different movements: got %+v want %+v", res1Replay.Movements, res1.Movements)
	}

	// Same operationId with modified countedQty -> 422 VALIDATION_ERROR.
	recSub1Mismatch := doReq("/v1/cycle-counts/"+cc1ID.String()+"/submit", "tok-use", map[string]any{
		"operationId": cc1OpID.String(),
		"lines": []map[string]any{
			{"itemId": consItem.ID.String(), "countedQty": 99},
			{"itemId": expItem.ID.String(), "countedQty": 4},
		},
	})
	if recSub1Mismatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mismatched replay cycle count status=%d body=%s, want 422", recSub1Mismatch.Code, recSub1Mismatch.Body.String())
	}

	// 3. Second cycle count attempts positive delta (+1) on expirable_consumable alongside valid consItem (+1).
	//    Entire TX must roll back with 422 BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT (consItem remains at 5).
	cc2ID := mustV7(t)
	if rec := doReq("/v1/cycle-counts", "tok-use", map[string]any{"id": cc2ID.String(), "locationId": loc.ID.String()}); rec.Code != http.StatusCreated {
		t.Fatalf("start cycle count 2 status=%d", rec.Code)
	}
	recSub2 := doReq("/v1/cycle-counts/"+cc2ID.String()+"/submit", "tok-use", map[string]any{
		"lines": []map[string]any{
			{"itemId": consItem.ID.String(), "countedQty": 6}, // would be +1
			{"itemId": expItem.ID.String(), "countedQty": 5},  // would be +1 on expirable -> 422!
		},
	})
	if recSub2.Code != http.StatusUnprocessableEntity || !strings.Contains(recSub2.Body.String(), httputil.CodeBatchRequiredPositiveAdjust) {
		t.Fatalf("expirable surplus got status=%d body=%s, want 422 BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT", recSub2.Code, recSub2.Body.String())
	}

	// Verify rollback: consItem stock must still be 5 and cc2 must remain in_progress.
	var consQty int
	if err := pool.QueryRow(ctx, `SELECT qty_on_hand FROM magatzem.stock_balances WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3`,
		wsID, consItem.ID, loc.ID).Scan(&consQty); err != nil {
		t.Fatalf("query cons stock after rollback: %v", err)
	}
	if consQty != 5 {
		t.Fatalf("expected consItem qty rolled back to 5, got %d", consQty)
	}
	var cc2Status string
	if err := pool.QueryRow(ctx, `SELECT status FROM magatzem.cycle_counts WHERE id = $1`, cc2ID).Scan(&cc2Status); err != nil {
		t.Fatalf("query cc2 status: %v", err)
	}
	if cc2Status != "in_progress" {
		t.Fatalf("expected cc2 status in_progress after rollback, got %q", cc2Status)
	}
	_ = uuid.Nil
}
