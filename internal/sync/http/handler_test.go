package synchttp_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authapp "github.com/odiseo0/magatzem-api/internal/auth/application"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/auth/oidc"
	authrepo "github.com/odiseo0/magatzem-api/internal/auth/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	syncapp "github.com/odiseo0/magatzem-api/internal/sync/application"
	syncdomain "github.com/odiseo0/magatzem-api/internal/sync/domain"
	synchttp "github.com/odiseo0/magatzem-api/internal/sync/http"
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

func signJWT(t *testing.T, priv *rsa.PrivateKey, issuer, aud, kid, sub string, now time.Time) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": kid})
	claims, _ := json.Marshal(map[string]any{
		"iss":   issuer,
		"sub":   sub,
		"aud":   aud,
		"exp":   now.Add(10 * time.Minute).Unix(),
		"iat":   now.Unix(),
		"email": sub + "@magatzem.test",
		"name":  sub,
	})
	unsigned := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func doJSONReq(t *testing.T, method, url, token, wsID string, body any) (*http.Response, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if raw, ok := body.([]byte); ok {
			buf.Write(raw)
		} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode req: %v", err)
		}
	}
	req, err := http.NewRequest(method, url, &buf)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if wsID != "" {
		req.Header.Set("X-Workspace-Id", wsID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do(%s %s): %v", method, url, err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	return resp, out.Bytes()
}

func TestSyncHTTPEndpointsAndCrossReplay(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 12)
	now := time.Now().UTC().Truncate(time.Second)

	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	const oidcAud = "magatzem-sync-http-test"
	const oidcKid = "sync-test-k1"
	var issuerURL string

	oidcMux := http.NewServeMux()
	oidcMux.HandleFunc("GET /application/o/magatzem/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":   issuerURL,
			"jwks_uri": issuerURL + "jwks/",
		})
	})
	oidcMux.HandleFunc("GET /application/o/magatzem/jwks/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []any{map[string]any{
				"kty": "RSA", "use": "sig", "alg": "RS256", "kid": oidcKid,
				"n": base64.RawURLEncoding.EncodeToString(rsaPriv.PublicKey.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString([]byte{1, 0, 1}),
			}},
		})
	})
	oidcSrv := httptest.NewServer(oidcMux)
	t.Cleanup(oidcSrv.Close)
	issuerURL = oidcSrv.URL + "/application/o/magatzem/"

	verifier, err := oidc.NewVerifier(oidc.Config{
		IssuerURL: issuerURL, Audience: oidcAud, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("oidc.NewVerifier: %v", err)
	}

	auditRepo := auditrepo.NewPostgresRepository()
	authSvc := authapp.NewService(pool, authrepo.NewPostgresRepository(), verifier, authdomain.AuthPublicConfig{
		Provider: "authentik", IssuerURL: issuerURL, Audience: oidcAud,
	})
	authSvc.WithClock(func() time.Time { return now })
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	wsSvc.WithClock(func() time.Time { return now })
	irepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, irepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, irepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, irepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, irepo, auditRepo, wsSvc)
	alertTplSvc := invapp.NewAlertTemplateService(pool, irepo, auditRepo, wsSvc)
	srepo := syncrepo.NewPostgresRepository()
	syncReadSvc := syncapp.NewReadService(pool, srepo, wsSvc)
	syncOpsSvc := syncapp.NewOperationsService(pool, srepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)
	syncConflictSvc := syncapp.NewConflictService(pool, srepo, auditRepo, wsSvc)

	shutdownCh := make(chan struct{})
	var sseNow atomic.Pointer[time.Time]
	initialNow := now
	sseNow.Store(&initialNow)
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	authMw := httputil.Auth(authSvc, logger)
	mux := http.NewServeMux()
	invhttp.NewMovementHandler(movSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewAlertTemplateHandler(alertTplSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	synchttp.NewHandler(syncReadSvc, syncOpsSvc, authMw, wsSvc, logger).
		WithConflictService(syncConflictSvc).
		WithStreamIntervals(50*time.Millisecond, 2*time.Second).
		WithShutdownSignal(shutdownCh).
		WithClock(func() time.Time { return *sseNow.Load() }).
		RegisterRoutes(mux)
	apiSrv := httptest.NewServer(httputil.Chain(mux, httputil.RequestID, httputil.RecoverPanic(logger)))
	t.Cleanup(apiSrv.Close)

	ownerID := mustV7(t)
	readerID := mustV7(t)
	outsiderID := mustV7(t)
	wsID := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name, auth_issuer, external_subject)
		VALUES ($1, 'http-owner@magatzem.test', 'HTTP Owner', $4, 'sub-owner'),
		       ($2, 'http-reader@magatzem.test', 'HTTP Reader', $4, 'sub-reader'),
		       ($3, 'http-out@magatzem.test', 'HTTP Outsider', $4, 'sub-out')
	`, ownerID, readerID, outsiderID, issuerURL); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'HTTP Sync WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed ws: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), wsID, ownerID, mustV7(t), readerID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	ownerJWT := signJWT(t, rsaPriv, issuerURL, oidcAud, oidcKid, "sub-owner", now)
	readerJWT := signJWT(t, rsaPriv, issuerURL, oidcAud, oidcKid, "sub-reader", now)
	outsiderJWT := signJWT(t, rsaPriv, issuerURL, oidcAud, oidcKid, "sub-out", now)

	// Seed 1 location & 1 item via services for movement test.
	ownerP := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: ownerID}
	loc, err := locSvc.Create(ctx, ownerP, wsID, invapp.CreateLocationInput{
		Name: "Zona A", Code: "Z-A", LocationType: domain.LocationTypeZone,
	})
	if err != nil {
		t.Fatalf("create loc: %v", err)
	}
	item, err := itemSvc.Create(ctx, ownerP, wsID, invapp.CreateItemInput{
		Name: "Mascarilla", ItemKind: domain.ItemKindConsumable, Category: "EPP", BaseUnit: domain.BaseUnitBox,
	})
	if err != nil {
		t.Fatalf("create item: %v", err)
	}

	// 1. GET /v1/sync/snapshot
	resp, body := doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/snapshot", readerJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control=no-store, got %q", resp.Header.Get("Cache-Control"))
	}
	var snap syncdomain.SyncSnapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.Cursor <= 0 || len(snap.Items) != 1 || len(snap.Locations) != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// 2. POST /v1/sync/operations with valid purchase_in + INSUFFICIENT_STOCK + online-only rejected.
	opIn := mustV7(t)
	opFailOut := mustV7(t)
	opOnline := mustV7(t)
	resp, body = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/operations", ownerJWT, wsID.String(), map[string]any{
		"deviceId": "dev_http_01",
		"operations": []map[string]any{
			{
				"operationId": opIn,
				"action":      "RecordMovement",
				"payload": map[string]any{
					"itemId": item.ID, "locationId": loc.ID, "movementKind": "purchase_in",
					"captureMethod": "manual", "qtyDelta": 4,
				},
			},
			{
				"operationId": opFailOut,
				"action":      "RecordMovement",
				"payload": map[string]any{
					"itemId": item.ID, "locationId": loc.ID, "movementKind": "usage_out",
					"captureMethod": "qr", "qtyDelta": -9,
				},
			},
			{
				"operationId": opOnline,
				"action":      "SetMemberPermissions",
				"payload":     map[string]any{"userId": readerID},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("operations status=%d body=%s", resp.StatusCode, body)
	}
	var opsRes syncdomain.SyncOperationsResult
	if err := json.Unmarshal(body, &opsRes); err != nil {
		t.Fatalf("decode operations: %v", err)
	}
	if len(opsRes.Results) != 3 ||
		opsRes.Results[0].Status != syncdomain.ReceiptApplied ||
		opsRes.Results[1].Status != syncdomain.ReceiptConflict ||
		opsRes.Results[2].Status != syncdomain.ReceiptRejected {
		t.Fatalf("unexpected operations results: %+v", opsRes.Results)
	}

	// 3. Cross-endpoint HTTP replay: POST /v1/movements with opIn -> 200 OK + Idempotent-Replayed: true.
	resp, body = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/movements", ownerJWT, wsID.String(), map[string]any{
		"operationId":   opIn,
		"itemId":        item.ID,
		"locationId":    loc.ID,
		"movementKind":  "purchase_in",
		"captureMethod": "manual",
		"qtyDelta":      4,
	})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("cross replay status=%d header=%q body=%s", resp.StatusCode, resp.Header.Get("Idempotent-Replayed"), body)
	}

	// 4. GET /v1/sync/changes after snap.Cursor
	resp, body = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/changes?cursor="+strconv.FormatInt(snap.Cursor, 10)+"&limit=500", readerJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("changes status=%d body=%s", resp.StatusCode, body)
	}
	var changesRes syncdomain.SyncChangesResult
	if err := json.Unmarshal(body, &changesRes); err != nil {
		t.Fatalf("decode changes: %v", err)
	}
	if len(changesRes.Changes) < 2 || changesRes.NextCursor <= snap.Cursor {
		t.Fatalf("unexpected changes after opIn: %+v", changesRes)
	}

	// 5. Validation & RBAC guards.
	resp, _ = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/changes?cursor=-1", ownerJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative cursor status=%d, want 400", resp.StatusCode)
	}
	resp, _ = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/changes?limit=501", ownerJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("limit 501 status=%d, want 400", resp.StatusCode)
	}
	resp, _ = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/changes?audience=members", readerJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("reader audience=members status=%d, want 403", resp.StatusCode)
	}
	resp, _ = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/operations", ownerJWT, wsID.String(), []byte(`{"deviceId":"d","operations":[],"extra":true}`))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field body status=%d, want 400", resp.StatusCode)
	}
	resp, _ = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/snapshot", outsiderJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider snapshot status=%d, want 403", resp.StatusCode)
	}
	resp, _ = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/operations", outsiderJWT, wsID.String(), map[string]any{
		"deviceId": "dev_out",
		"operations": []map[string]any{
			{"operationId": mustV7(t), "action": "CreateLocation", "payload": map[string]any{}},
		},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider operations status=%d, want 403", resp.StatusCode)
	}

	// 6. Integration token with inventory:read gets valid WorkspaceContext on Snapshot and 403 on POST /v1/sync/operations.
	tok, err := wsSvc.CreateIntegrationToken(ctx, ownerP, wsID, "SyncReader", []string{wsdomain.ScopeInventoryRead}, nil)
	if err != nil {
		t.Fatalf("CreateIntegrationToken: %v", err)
	}
	resp, body = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/snapshot", tok.Token, wsID.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("integration snapshot status=%d body=%s", resp.StatusCode, body)
	}
	var tokSnap syncdomain.SyncSnapshot
	if err := json.Unmarshal(body, &tokSnap); err != nil {
		t.Fatalf("decode integration snapshot: %v", err)
	}
	if tokSnap.Workspace.Role != "integration" ||
		tokSnap.Workspace.Permissions.InventoryRead != wsdomain.PermissionGranted ||
		tokSnap.Workspace.Permissions.InventoryUse != wsdomain.PermissionNone {
		t.Fatalf("unexpected integration WorkspaceContext: %+v", tokSnap.Workspace)
	}
	resp, _ = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/operations", tok.Token, wsID.String(), map[string]any{
		"deviceId": "dev_tok",
		"operations": []map[string]any{
			{"operationId": mustV7(t), "action": "CreateLocation", "payload": map[string]any{"name": "X", "code": "X", "locationType": "bin"}},
		},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("inventory:read token POST /v1/sync/operations status=%d, want 403", resp.StatusCode)
	}

	// 7. Escalated conflict resolution & GET /v1/alerts/summary pendingReviewCount (2 -> 1 -> 0).
	resp, body = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/alerts/summary", readerJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alerts summary before resolve status=%d body=%s", resp.StatusCode, body)
	}
	var sumBefore domain.AlertsSummary
	if err := json.Unmarshal(body, &sumBefore); err != nil {
		t.Fatalf("decode alerts summary: %v", err)
	}
	if sumBefore.PendingReviewCount != 2 {
		t.Fatalf("pendingReviewCount before resolve=%d, want 2", sumBefore.PendingReviewCount)
	}

	// Human-only guard rejects integration token even with inventory:manage scope.
	mgrTok, err := wsSvc.CreateIntegrationToken(ctx, ownerP, wsID, "BotMgr", []string{wsdomain.ScopeInventoryManage}, nil)
	if err != nil {
		t.Fatalf("create mgr token: %v", err)
	}
	resp, _ = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/conflicts/"+opFailOut.String()+"/resolve", mgrTok.Token, wsID.String(), map[string]any{"resolution": "discard"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("integration token resolve conflict status=%d, want 403", resp.StatusCode)
	}

	// Applied operation cannot be resolved as a conflict -> 422.
	resp, _ = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/conflicts/"+opIn.String()+"/resolve", ownerJWT, wsID.String(), map[string]any{"resolution": "discard"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("applied op resolve conflict status=%d, want 422", resp.StatusCode)
	}

	// Resolve opFailOut (discard -> pendingReviewCount=1), replay identically, then conflict on changed resolution (409).
	resolvePayload := map[string]any{"resolution": "discard", "note": "Verified shelf empty"}
	resp, body = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/conflicts/"+opFailOut.String()+"/resolve", ownerJWT, wsID.String(), resolvePayload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve conflict status=%d body=%s", resp.StatusCode, body)
	}
	var resResolve syncdomain.ResolveConflictResult
	if err := json.Unmarshal(body, &resResolve); err != nil {
		t.Fatalf("decode resolve conflict: %v", err)
	}
	if resResolve.PendingReviewCount != 1 || resResolve.ResolutionKind != syncdomain.ResolutionDiscard {
		t.Fatalf("unexpected resolve result: %+v", resResolve)
	}

	resp, _ = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/conflicts/"+opFailOut.String()+"/resolve", ownerJWT, wsID.String(), resolvePayload)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay resolve status=%d header=%q", resp.StatusCode, resp.Header.Get("Idempotent-Replayed"))
	}
	resp, _ = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/conflicts/"+opFailOut.String()+"/resolve", ownerJWT, wsID.String(), map[string]any{"resolution": "retry"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("conflicting re-resolve status=%d, want 409", resp.StatusCode)
	}

	// Resolve opOnline -> pendingReviewCount drops to 0.
	resp, body = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/conflicts/"+opOnline.String()+"/resolve", ownerJWT, wsID.String(), map[string]any{"resolution": "discard"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve second receipt status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/alerts/summary", readerJWT, wsID.String(), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alerts summary after resolve status=%d", resp.StatusCode)
	}
	var sumAfter domain.AlertsSummary
	if err := json.Unmarshal(body, &sumAfter); err != nil {
		t.Fatalf("decode alerts summary after: %v", err)
	}
	if sumAfter.PendingReviewCount != 0 {
		t.Fatalf("pendingReviewCount after resolving both=%d, want 0", sumAfter.PendingReviewCount)
	}

	// 8. SSE GET /v1/sync/stream: invalid Last-Event-ID -> 400, live sync_changed delivery + Last-Event-ID catch-up.
	respBadSSE, _ := doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/stream?cursor=-5", readerJWT, wsID.String(), nil)
	if respBadSSE.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad cursor SSE status=%d, want 400", respBadSSE.StatusCode)
	}

	sseCtx, cancelSSE := context.WithTimeout(ctx, 15*time.Second)
	defer cancelSSE()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, apiSrv.URL+"/v1/sync/stream", nil)
	if err != nil {
		t.Fatalf("sse NewRequest: %v", err)
	}
	sseReq.Header.Set("Authorization", "Bearer "+readerJWT)
	sseReq.Header.Set("X-Workspace-Id", wsID.String())
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("sse Do: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: status=%d ct=%q", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}

	lineCh := make(chan string, 64)
	scanErrCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			lineCh <- sc.Text()
		}
		scanErrCh <- sc.Err()
	}()

	waitForSSELine := func(substr string) {
		t.Helper()
		deadline := time.NewTimer(10 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case l := <-lineCh:
				if strings.Contains(l, substr) {
					return
				}
			case err := <-scanErrCh:
				t.Fatalf("SSE stream ended early waiting for %q: err=%v", substr, err)
			case <-deadline.C:
				t.Fatalf("timeout waiting for SSE line containing %q", substr)
			}
		}
	}

	waitForSSELine(": connected")

	// Trigger a catalog mutation and verify SSE emits sync_changed with cursor JSON without leaking payloads.
	resp, body = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/operations", ownerJWT, wsID.String(), map[string]any{
		"deviceId": "dev_sse",
		"operations": []map[string]any{
			{
				"operationId": mustV7(t),
				"action":      "CreateLocation",
				"payload":     map[string]any{"name": "SSE Dock", "code": "SSE-01", "locationType": "zone"},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("trigger SSE mutation status=%d body=%s", resp.StatusCode, body)
	}
	var trigRes syncdomain.SyncOperationsResult
	if err := json.Unmarshal(body, &trigRes); err != nil || len(trigRes.Results) != 1 || trigRes.Results[0].Status != syncdomain.ReceiptApplied {
		t.Fatalf("unexpected trigger SSE mutation receipt: err=%v body=%s", err, body)
	}
	waitForSSELine("event: sync_changed")
	waitForSSELine(`data: {"cursor":`)
	cancelSSE()

	// Verify Last-Event-ID=0 catches up immediately on connect.
	catchCtx, cancelCatch := context.WithTimeout(ctx, 3*time.Second)
	defer cancelCatch()
	catchReq, _ := http.NewRequestWithContext(catchCtx, http.MethodGet, apiSrv.URL+"/v1/sync/stream", nil)
	catchReq.Header.Set("Authorization", "Bearer "+readerJWT)
	catchReq.Header.Set("X-Workspace-Id", wsID.String())
	catchReq.Header.Set("Last-Event-ID", "0")
	catchResp, err := http.DefaultClient.Do(catchReq)
	if err != nil {
		t.Fatalf("catch-up SSE Do: %v", err)
	}
	defer catchResp.Body.Close()
	scCatch := bufio.NewScanner(catchResp.Body)
	seenCatchUp := false
	for i := 0; i < 10 && scCatch.Scan(); i++ {
		if strings.Contains(scCatch.Text(), "event: sync_changed") {
			seenCatchUp = true
			break
		}
	}
	if !seenCatchUp {
		t.Fatal("expected immediate sync_changed catch-up event for Last-Event-ID: 0")
	}
	_ = catchResp.Body.Close()

	// 9. Strict query validation rejects unknown params on sync endpoints.
	if rBadQ, _ := doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/snapshot?unexpected=1", readerJWT, wsID.String(), nil); rBadQ.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown query on snapshot status=%d, want 400", rBadQ.StatusCode)
	}
	if rBadQ2, _ := doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/changes?unexpected=1", readerJWT, wsID.String(), nil); rBadQ2.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown query on changes status=%d, want 400", rBadQ2.StatusCode)
	}

	// 10. Pre-existing IngestRfidScanSession receipt replayed in /v1/sync/operations rejects with VALIDATION_ERROR (never 500).
	opScanExisting := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.sync_operation_receipts (workspace_id, operation_id, action, status, response_json)
		VALUES ($1, $2, 'IngestRfidScanSession', 'applied', '{"requestHash":"abc","result":{}}'::jsonb)
	`, wsID, opScanExisting); err != nil {
		t.Fatalf("seed scan receipt: %v", err)
	}
	resp, body = doJSONReq(t, http.MethodPost, apiSrv.URL+"/v1/sync/operations", ownerJWT, wsID.String(), map[string]any{
		"deviceId": "dev_scan_replay",
		"operations": []map[string]any{
			{
				"operationId": opScanExisting,
				"action":      "IngestRfidScanSession",
				"payload":     map[string]any{"sourceApp": "handheld"},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scan replay in sync batch status=%d body=%s, want 200", resp.StatusCode, body)
	}
	var scanReplayRes syncdomain.SyncOperationsResult
	if err := json.Unmarshal(body, &scanReplayRes); err != nil || len(scanReplayRes.Results) != 1 || scanReplayRes.Results[0].Status != syncdomain.ReceiptRejected {
		t.Fatalf("expected rejected receipt for IngestRfidScanSession in sync batch, got err=%v body=%s", err, body)
	}

	// 11. Mid-stream JWT expiry emits event: revoked {"reason":"token_expired"} and closes the SSE stream.
	expCtx, cancelExp := context.WithTimeout(ctx, 5*time.Second)
	defer cancelExp()
	expReq, _ := http.NewRequestWithContext(expCtx, http.MethodGet, apiSrv.URL+"/v1/sync/stream", nil)
	expReq.Header.Set("Authorization", "Bearer "+readerJWT)
	expReq.Header.Set("X-Workspace-Id", wsID.String())
	expResp, err := http.DefaultClient.Do(expReq)
	if err != nil {
		t.Fatalf("expiry test SSE Do: %v", err)
	}
	defer expResp.Body.Close()
	expSc := bufio.NewScanner(expResp.Body)
	if !expSc.Scan() || !strings.Contains(expSc.Text(), ": connected") {
		t.Fatalf("expected : connected on expiry SSE stream, err=%v", expSc.Err())
	}
	expiredClock := now.Add(20 * time.Minute)
	sseNow.Store(&expiredClock)
	seenExpiredEvent := false
	for expSc.Scan() {
		line := expSc.Text()
		if strings.Contains(line, `"reason":"token_expired"`) {
			seenExpiredEvent = true
			break
		}
	}
	if !seenExpiredEvent {
		t.Fatalf("expected token_expired revoked event on SSE stream after JWT expiry, scanErr=%v", expSc.Err())
	}
	_ = expResp.Body.Close()
	resetClock := now
	sseNow.Store(&resetClock)

	// 12. Closing shutdownCh gracefully terminates active SSE streams while normal REST requests still succeed.
	sdCtx, cancelSD := context.WithTimeout(ctx, 5*time.Second)
	defer cancelSD()
	sdReq, _ := http.NewRequestWithContext(sdCtx, http.MethodGet, apiSrv.URL+"/v1/sync/stream", nil)
	sdReq.Header.Set("Authorization", "Bearer "+readerJWT)
	sdReq.Header.Set("X-Workspace-Id", wsID.String())
	sdResp, err := http.DefaultClient.Do(sdReq)
	if err != nil {
		t.Fatalf("shutdown test SSE Do: %v", err)
	}
	defer sdResp.Body.Close()
	sdSc := bufio.NewScanner(sdResp.Body)
	if !sdSc.Scan() || !strings.Contains(sdSc.Text(), ": connected") {
		t.Fatalf("expected : connected on shutdown SSE stream, err=%v", sdSc.Err())
	}
	close(shutdownCh)
	doneCh := make(chan bool, 1)
	go func() {
		for sdSc.Scan() {
		}
		doneCh <- sdSc.Err() == nil
	}()
	select {
	case cleanEOF := <-doneCh:
		if !cleanEOF {
			t.Fatalf("expected clean EOF on SSE stream after shutdown signal, got err=%v", sdSc.Err())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SSE stream did not terminate after shutdownCh closed")
	}
	if respAfter, _ := doJSONReq(t, http.MethodGet, apiSrv.URL+"/v1/sync/snapshot", readerJWT, wsID.String(), nil); respAfter.StatusCode != http.StatusOK {
		t.Fatalf("snapshot after shutdownCh close status=%d, want 200", respAfter.StatusCode)
	}

	// 13. SSE stream rejects blank cursor=, blank Last-Event-ID, and duplicate Last-Event-ID with 400.
	blankCurReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiSrv.URL+"/v1/sync/stream?cursor=", nil)
	blankCurReq.Header.Set("Authorization", "Bearer "+readerJWT)
	blankCurReq.Header.Set("X-Workspace-Id", wsID.String())
	blankCurResp, err := http.DefaultClient.Do(blankCurReq)
	if err != nil {
		t.Fatalf("blank cursor SSE Do: %v", err)
	}
	_ = blankCurResp.Body.Close()
	if blankCurResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("blank cursor status=%d, want 400", blankCurResp.StatusCode)
	}

	blankLEIReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiSrv.URL+"/v1/sync/stream", nil)
	blankLEIReq.Header.Set("Authorization", "Bearer "+readerJWT)
	blankLEIReq.Header.Set("X-Workspace-Id", wsID.String())
	blankLEIReq.Header.Set("Last-Event-ID", "   ")
	blankLEIResp, err := http.DefaultClient.Do(blankLEIReq)
	if err != nil {
		t.Fatalf("blank Last-Event-ID SSE Do: %v", err)
	}
	_ = blankLEIResp.Body.Close()
	if blankLEIResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("blank Last-Event-ID status=%d, want 400", blankLEIResp.StatusCode)
	}

	dupLEIReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiSrv.URL+"/v1/sync/stream", nil)
	dupLEIReq.Header.Set("Authorization", "Bearer "+readerJWT)
	dupLEIReq.Header.Set("X-Workspace-Id", wsID.String())
	dupLEIReq.Header.Add("Last-Event-ID", "1")
	dupLEIReq.Header.Add("Last-Event-ID", "2")
	dupLEIResp, err := http.DefaultClient.Do(dupLEIReq)
	if err != nil {
		t.Fatalf("duplicate Last-Event-ID SSE Do: %v", err)
	}
	_ = dupLEIResp.Body.Close()
	if dupLEIResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate Last-Event-ID status=%d, want 400", dupLEIResp.StatusCode)
	}
}
