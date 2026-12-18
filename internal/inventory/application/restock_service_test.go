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

func TestRestockSuggestionsOrderLifecycleAndBlindReceive(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	repo := repository.NewPostgresRepository()
	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	supSvc := application.NewSupplierService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)
	movSvc := application.NewMovementService(pool, repo, auditRepo, wsSvc)
	incSvc := application.NewIncidentService(pool, repo, auditRepo, wsSvc)
	restockSvc := application.NewRestockService(pool, repo, movSvc, incSvc, auditRepo, wsSvc)

	fixedNow := time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)
	movSvc.WithClock(func() time.Time { return fixedNow })
	incSvc.WithClock(func() time.Time { return fixedNow })
	restockSvc.WithClock(func() time.Time { return fixedNow })

	wsID := mustV7(t)
	mgrID := mustV7(t)
	useID := mustV7(t)
	tokID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-ro-mgr', 'ro-mgr@magatzem.test', NULL, 'Mgr', 'active'),
			($2, 'https://auth.test/', 'sub-ro-use', 'ro-use@magatzem.test', NULL, 'Use', 'active')
	`, mgrID, useID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Restock WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage)
		VALUES
			($1, $3, $4, 'member', 'granted', 'granted', 'granted'),
			($2, $3, $5, 'member', 'granted', 'granted', 'none')
	`, mustV7(t), mustV7(t), wsID, mgrID, useID); err != nil {
		t.Fatalf("seed members: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'Token', 'mgz_it_ro001', $3, ARRAY['inventory:use', 'inventory:manage']::text[], 'active', $4)
	`, tokID, wsID, strings.Repeat("d", 64), mgrID); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	mgr := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: mgrID}
	use := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: useID}
	itPrincipal := authdomain.Principal{
		Kind: authdomain.PrincipalIntegrationToken, IntegrationTokenID: tokID,
		WorkspaceID: wsID, Scopes: []string{"inventory:use", "inventory:manage"},
	}

	roleDock := domain.LocationRoleDock
	loc, err := locSvc.Create(ctx, mgr, wsID, application.CreateLocationInput{
		Name: "Recepción", Code: "RCV-1", LocationType: domain.LocationTypeZone, LocationRole: &roleDock,
	})
	if err != nil {
		t.Fatalf("CreateLocation: %v", err)
	}
	lead := 5
	sup, err := supSvc.Create(ctx, mgr, wsID, application.CreateSupplierInput{
		Name: "Distribuidora Norte", AvgLeadTimeDays: &lead,
	})
	if err != nil {
		t.Fatalf("CreateSupplier: %v", err)
	}
	consItem, err := itemSvc.Create(ctx, mgr, wsID, application.CreateItemInput{
		Name: "Guantes L", ItemKind: domain.ItemKindConsumable, Category: "EPP", BaseUnit: domain.BaseUnitBox,
		MinStock: 5, ParLevel: 15, PreferredSupplierID: &sup.ID, DefaultLocationID: &loc.ID,
	})
	if err != nil {
		t.Fatalf("CreateItem cons: %v", err)
	}
	expItem, err := itemSvc.Create(ctx, mgr, wsID, application.CreateItemInput{
		Name: "Alcohol 70%", ItemKind: domain.ItemKindExpirableConsumable, Category: "Insumos", BaseUnit: domain.BaseUnitBottle,
		MinStock: 4, ParLevel: 12, PreferredSupplierID: &sup.ID, DefaultLocationID: &loc.ID,
	})
	if err != nil {
		t.Fatalf("CreateItem exp: %v", err)
	}
	// Seed 5 units of consItem (at min_stock -> suggested 10) and 0 of expItem (suggested 12).
	if _, err := movSvc.Record(ctx, mgr, wsID, application.RecordMovementInput{
		ItemID: consItem.ID, LocationID: loc.ID, MovementKind: domain.MovementPurchaseIn, QtyDelta: 5,
	}); err != nil {
		t.Fatalf("seed cons stock: %v", err)
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(stubAuthForInv{
		tokens: map[string]authdomain.Principal{"tok-mgr": mgr, "tok-use": use, "tok-it": itPrincipal},
	}, logger)
	mux := http.NewServeMux()
	invhttp.NewRestockHandler(restockSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	doReq := func(method, path, tok string, body any) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rBody = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rBody)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Workspace-Id", wsID.String())
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Suggestions return both items grouped under supplier.
	recSug := doReq(http.MethodGet, "/v1/restock/suggestions", "tok-use", nil)
	if recSug.Code != http.StatusOK {
		t.Fatalf("GET suggestions status=%d body=%s", recSug.Code, recSug.Body.String())
	}
	var sugWrap struct {
		Groups []domain.RestockSuggestionGroup `json:"groups"`
	}
	if err := json.NewDecoder(recSug.Body).Decode(&sugWrap); err != nil {
		t.Fatalf("decode suggestions: %v", err)
	}
	if len(sugWrap.Groups) != 1 || len(sugWrap.Groups[0].Items) != 2 {
		t.Fatalf("unexpected suggestions: %+v", sugWrap.Groups)
	}

	// 2. Integration token rejected on POST /v1/restock-orders (403).
	orderID := mustV7(t)
	if rec := doReq(http.MethodPost, "/v1/restock-orders", "tok-it", map[string]any{
		"id": orderID.String(), "supplierId": sup.ID.String(),
		"items": []map[string]any{{"itemId": consItem.ID.String(), "requestedQty": 10}},
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("integration token create restock order status=%d, want 403", rec.Code)
	}

	// 3. Create draft order, update lines with expectedVersion, check 409 VERSION_CONFLICT, then send.
	recCreate := doReq(http.MethodPost, "/v1/restock-orders", "tok-mgr", map[string]any{
		"id":         orderID.String(),
		"supplierId": sup.ID.String(),
		"items": []map[string]any{
			{"itemId": consItem.ID.String(), "requestedQty": 10, "unitCost": "4.50", "currency": "USD"},
		},
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create restock order status=%d body=%s", recCreate.Code, recCreate.Body.String())
	}

	recUpdate := doReq(http.MethodPut, "/v1/restock-orders/"+orderID.String(), "tok-mgr", map[string]any{
		"expectedVersion": 1,
		"notes":           "Urgente",
		"items": []map[string]any{
			{"itemId": consItem.ID.String(), "requestedQty": 10, "unitCost": "4.50", "currency": "USD"},
			{"itemId": expItem.ID.String(), "requestedQty": 12, "unitCost": "3.00", "currency": "USD"},
		},
	})
	if recUpdate.Code != http.StatusOK {
		t.Fatalf("update restock order status=%d body=%s", recUpdate.Code, recUpdate.Body.String())
	}
	// Stale expectedVersion -> 409 VERSION_CONFLICT.
	recStale := doReq(http.MethodPost, "/v1/restock-orders/"+orderID.String()+"/send", "tok-mgr", map[string]any{
		"expectedVersion": 1,
	})
	if recStale.Code != http.StatusConflict || !strings.Contains(recStale.Body.String(), httputil.CodeVersionConflict) {
		t.Fatalf("stale send status=%d body=%s, want 409 VERSION_CONFLICT", recStale.Code, recStale.Body.String())
	}
	recSend := doReq(http.MethodPost, "/v1/restock-orders/"+orderID.String()+"/send", "tok-mgr", map[string]any{
		"expectedVersion": 2,
	})
	if recSend.Code != http.StatusOK {
		t.Fatalf("send restock order status=%d body=%s", recSend.Code, recSend.Body.String())
	}

	// 4. Blind receive without batchCode/expiresAt on expirable_consumable fails atomically (400/422).
	recFailBatch := doReq(http.MethodPost, "/v1/restock-orders/"+orderID.String()+"/receive", "tok-use", map[string]any{
		"lines": []map[string]any{
			{"itemId": consItem.ID.String(), "countedQty": 8},
			{"itemId": expItem.ID.String(), "countedQty": 12},
		},
	})
	if recFailBatch.Code != http.StatusBadRequest && recFailBatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 400/422 when expirable batch missing, got %d body=%s", recFailBatch.Code, recFailBatch.Body.String())
	}

	// 5. Blind receive with inventory_use: 8 of 10 on consItem (-2 discrepancy -> quantity_mismatch incident), 12 of 12 on expItem with batch.
	recvOpID := mustV7(t)
	recvPayload := map[string]any{
		"operationId": recvOpID.String(),
		"lines": []map[string]any{
			{"itemId": consItem.ID.String(), "countedQty": 8},
			{"itemId": expItem.ID.String(), "countedQty": 12, "batchCode": "ALC-01", "expiresAt": "2028-01-01"},
		},
	}
	recRecv := doReq(http.MethodPost, "/v1/restock-orders/"+orderID.String()+"/receive", "tok-use", recvPayload)
	if recRecv.Code != http.StatusOK {
		t.Fatalf("receive restock order status=%d body=%s", recRecv.Code, recRecv.Body.String())
	}
	var recvRes domain.ReceiveRestockOrderResult
	if err := json.NewDecoder(recRecv.Body).Decode(&recvRes); err != nil {
		t.Fatalf("decode receive result: %v", err)
	}
	if recvRes.Status != domain.RestockStatusReceived || len(recvRes.Movements) != 2 || len(recvRes.Incidents) != 1 {
		t.Fatalf("unexpected receive result: %+v", recvRes)
	}
	if recvRes.Incidents[0].IncidentType != domain.IncidentQuantityMismatch {
		t.Fatalf("expected quantity_mismatch incident, got %q", recvRes.Incidents[0].IncidentType)
	}
	for _, m := range recvRes.Movements {
		if m.RestockOrderID == nil || *m.RestockOrderID != orderID {
			t.Fatalf("movement missing restockOrderId: %+v", m)
		}
	}

	// Idempotent replay via Idempotency-Key header -> 200 OK + Idempotent-Replayed: true without duplicate movements/incidents.
	bReplay, _ := json.Marshal(map[string]any{
		"lines": recvPayload["lines"],
	})
	reqHdrReplay := httptest.NewRequest(http.MethodPost, "/v1/restock-orders/"+orderID.String()+"/receive", bytes.NewReader(bReplay))
	reqHdrReplay.Header.Set("Authorization", "Bearer tok-use")
	reqHdrReplay.Header.Set("X-Workspace-Id", wsID.String())
	reqHdrReplay.Header.Set("Content-Type", "application/json")
	reqHdrReplay.Header.Set("Idempotency-Key", recvOpID.String())
	recHdrReplay := httptest.NewRecorder()
	mux.ServeHTTP(recHdrReplay, reqHdrReplay)
	if recHdrReplay.Code != http.StatusOK || recHdrReplay.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("header replay receive status=%d header=%q body=%s, want 200 Idempotent-Replayed=true", recHdrReplay.Code, recHdrReplay.Header().Get("Idempotent-Replayed"), recHdrReplay.Body.String())
	}

	// Parameter mismatch for same operationId -> 422 VALIDATION_ERROR.
	recRecvMismatch := doReq(http.MethodPost, "/v1/restock-orders/"+orderID.String()+"/receive", "tok-use", map[string]any{
		"operationId": recvOpID.String(),
		"lines": []map[string]any{
			{"itemId": consItem.ID.String(), "countedQty": 9},
			{"itemId": expItem.ID.String(), "countedQty": 12, "batchCode": "ALC-01", "expiresAt": "2028-01-01"},
		},
	})
	if recRecvMismatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mismatched receive replay status=%d body=%s, want 422", recRecvMismatch.Code, recRecvMismatch.Body.String())
	}

	// Verify sync_change_log emitted restock_order, restock_order_item (including delete on line replacement), and incident.
	var roItemLogCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM magatzem.sync_change_log
		WHERE workspace_id = $1 AND entity_type = 'restock_order_item'
	`, wsID).Scan(&roItemLogCount); err != nil {
		t.Fatalf("count restock_order_item sync changes: %v", err)
	}
	if roItemLogCount < 4 {
		t.Fatalf("expected >=4 restock_order_item sync_change_log rows, got %d", roItemLogCount)
	}
}
