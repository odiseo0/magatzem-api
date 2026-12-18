package synchttp_test

import (
	"bytes"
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
	srepo := syncrepo.NewPostgresRepository()
	syncReadSvc := syncapp.NewReadService(pool, srepo, wsSvc)
	syncOpsSvc := syncapp.NewOperationsService(pool, srepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)

	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	authMw := httputil.Auth(authSvc, logger)
	mux := http.NewServeMux()
	invhttp.NewMovementHandler(movSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	synchttp.NewHandler(syncReadSvc, syncOpsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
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
}
