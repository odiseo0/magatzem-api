package invhttp_test

import (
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
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authapp "github.com/odiseo0/magatzem-api/internal/auth/application"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/auth/oidc"
	authrepo "github.com/odiseo0/magatzem-api/internal/auth/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
	"github.com/odiseo0/magatzem-api/migrations"
)

type invTestHarness struct {
	pool    *pgxpool.Pool
	ctx     context.Context
	server  http.Handler
	signJWT func(sub, email, name string) string
	now     time.Time
}

func newInventoryHTTPTestHarness(t *testing.T) *invTestHarness {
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

	now := time.Now().UTC().Truncate(time.Second)
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	const oidcAud = "magatzem-inv-http-test"
	const oidcKid = "inv-test-k1"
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
		IssuerURL: issuerURL,
		Audience:  oidcAud,
		Now:       func() time.Time { return now },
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
	repository := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, repository, auditRepo, wsSvc)
	locSvc.WithClock(func() time.Time { return now })
	supSvc := invapp.NewSupplierService(pool, repository, auditRepo, wsSvc)
	supSvc.WithClock(func() time.Time { return now })
	itemSvc := invapp.NewItemService(pool, repository, auditRepo, wsSvc)
	itemSvc.WithClock(func() time.Time { return now })

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	mux := http.NewServeMux()
	authMw := httputil.Auth(authSvc, logger)
	invhttp.NewLocationHandler(locSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewSupplierHandler(supSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewItemHandler(itemSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	server := httputil.Chain(mux, httputil.RequestID, httputil.StructuredLogger(logger), httputil.RecoverPanic(logger))

	signJWT := func(sub, email, name string) string {
		hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": oidcKid})
		claims, _ := json.Marshal(map[string]any{
			"iss": issuerURL, "aud": oidcAud, "sub": sub, "email": email,
			"email_verified": true, "name": name,
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		})
		signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
		h := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, rsaPriv, crypto.SHA256, h[:])
		if err != nil {
			t.Fatalf("sign jwt: %v", err)
		}
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	return &invTestHarness{
		pool:    pool,
		ctx:     ctx,
		server:  server,
		signJWT: signJWT,
		now:     now,
	}
}

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func cleanupHTTPTestRows(t *testing.T, pool *pgxpool.Pool, wsIDs, userIDs []uuid.UUID) {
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

func seedIntegrationToken(t *testing.T, h *invTestHarness, wsID, createdByUserID uuid.UUID, name string, scopes []string) (uuid.UUID, string) {
	t.Helper()
	tokID := mustV7(t)
	raw, hashHex, err := authdomain.GenerateOpaqueToken("mgz_it_")
	if err != nil {
		t.Fatalf("GenerateOpaqueToken: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.integration_tokens
			(id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, $3, $4, $5, $6, 'active', $7)
	`, tokID, wsID, name, raw[:12], hashHex, scopes, createdByUserID); err != nil {
		t.Fatalf("seed integration token: %v", err)
	}
	return tokID, raw
}

func doJSONReq(t *testing.T, server http.Handler, method, path, token, wsID, body string) *httptest.ResponseRecorder {
	t.Helper()
	var bodyReader *bytes.Buffer
	if body != "" {
		bodyReader = bytes.NewBufferString(body)
	} else {
		bodyReader = &bytes.Buffer{}
	}
	req := httptest.NewRequest(method, path, bodyReader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if wsID != "" {
		req.Header.Set("X-Workspace-Id", wsID)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

func decodeAPIErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env httputil.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error envelope (%d): %v body=%s", rec.Code, err, rec.Body.String())
	}
	return env.Error.Code
}

func TestLocationsHTTPEndpointsAndRBAC(t *testing.T) {
	h := newInventoryHTTPTestHarness(t)

	managerID := mustV7(t)
	readerID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)
	cleanupHTTPTestRows(t, h.pool, []uuid.UUID{ws1, ws2}, []uuid.UUID{managerID, readerID})

	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.users (id, email, full_name, status)
		VALUES ($1, 'loc-mgr@magatzem.test', 'Manager', 'active'),
		       ($2, 'loc-rdr@magatzem.test', 'Reader', 'active')
	`, managerID, readerID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS HTTP Loc 1', 'UTC', 'USD'), ($2, 'WS HTTP Loc 2', 'UTC', 'USD')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'member', 'granted', 'granted', 'granted', 'none'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), ws1, managerID, mustV7(t), readerID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	mgrTok := h.signJWT("sub-loc-mgr", "loc-mgr@magatzem.test", "Manager")
	rdrTok := h.signJWT("sub-loc-rdr", "loc-rdr@magatzem.test", "Reader")

	parts := bytes.Split([]byte(mgrTok), []byte("."))
	claimsJSON, _ := base64.RawURLEncoding.DecodeString(string(parts[1]))
	var claims struct {
		Iss string `json:"iss"`
	}
	_ = json.Unmarshal(claimsJSON, &claims)
	if _, err := h.pool.Exec(h.ctx, `
		UPDATE magatzem.users SET auth_issuer = $1, external_subject = 'sub-loc-mgr' WHERE id = $2
	`, claims.Iss, managerID); err != nil {
		t.Fatalf("bind manager oidc: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `
		UPDATE magatzem.users SET auth_issuer = $1, external_subject = 'sub-loc-rdr' WHERE id = $2
	`, claims.Iss, readerID); err != nil {
		t.Fatalf("bind reader oidc: %v", err)
	}

	_, readIntTok := seedIntegrationToken(t, h, ws1, managerID, "loc-reader-int", []string{"inventory:read"})
	manageIntID, manageIntTok := seedIntegrationToken(t, h, ws1, managerID, "loc-manager-int", []string{"inventory:manage"})

	// 1. Reader and read-only integration token cannot POST /v1/locations (403); cross-workspace also 403.
	rec := doJSONReq(t, h.server, http.MethodPost, "/v1/locations", rdrTok, ws1.String(),
		`{"name":"WH","code":"WH-1","locationType":"warehouse"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("reader create location: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/locations", readIntTok, ws1.String(),
		`{"name":"WH","code":"WH-1","locationType":"warehouse"}`)
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("read integration token create location: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations", mgrTok, ws2.String(), "")
	if rec.Code != http.StatusForbidden || decodeAPIErrorCode(t, rec) != httputil.CodeForbiddenPermission {
		t.Fatalf("cross-workspace list: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// 2. Manager creates warehouse -> bin, and rejects unknown JSON fields.
	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/locations", mgrTok, ws1.String(),
		`{"name":"WH","code":"WH-1","locationType":"warehouse","unknown":true}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("unknown field: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/locations", mgrTok, ws1.String(),
		`{"name":"Almacen Principal","code":"WH-01","locationType":"warehouse"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create warehouse: got %d %s", rec.Code, rec.Body.String())
	}
	var wh domain.Location
	if err := json.Unmarshal(rec.Body.Bytes(), &wh); err != nil {
		t.Fatalf("unmarshal warehouse: %v", err)
	}

	rec = doJSONReq(t, h.server, http.MethodPost, "/v1/locations", manageIntTok, ws1.String(),
		`{"parentId":"`+wh.ID.String()+`","name":"Bin 1","code":"BIN-01","locationType":"bin","locationRole":"pick_face","rfidEpc":"e280http01","mapX":"5.5","mapY":"-2.25"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bin via integration token: got %d %s", rec.Code, rec.Body.String())
	}
	var bin domain.Location
	if err := json.Unmarshal(rec.Body.Bytes(), &bin); err != nil {
		t.Fatalf("unmarshal bin: %v", err)
	}

	// Audit record for integration token creation records integration_token_id.
	var intAuditCount int
	if err := h.pool.QueryRow(h.ctx, `
		SELECT COUNT(*) FROM magatzem.audit_events
		WHERE workspace_id = $1 AND entity_id = $2 AND integration_token_id = $3 AND actor_user_id IS NULL
	`, ws1, bin.ID, manageIntID).Scan(&intAuditCount); err != nil {
		t.Fatalf("query integration audit: %v", err)
	}
	if intAuditCount != 1 {
		t.Fatalf("expected 1 integration token audit row, got %d", intAuditCount)
	}

	// 3. Reader and integration token can list (filtered + tree) and lookup; invalid lookup combos return 400.
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations?parentId="+wh.ID.String()+"&locationType=bin&locationRole=pick_face&status=active", readIntTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered list via integration token: got %d %s", rec.Code, rec.Body.String())
	}
	var filteredResp struct {
		Items []domain.Location `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &filteredResp); err != nil {
		t.Fatalf("unmarshal filtered list: %v", err)
	}
	if filteredResp.Total != 1 || len(filteredResp.Items) != 1 || filteredResp.Items[0].ID != bin.ID {
		t.Fatalf("unexpected filtered list: %+v", filteredResp)
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations?parentId=root&page=1&limit=10", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list root locations: got %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []domain.Location `json:"items"`
		Total int               `json:"total"`
		Page  int               `json:"page"`
		Limit int               `json:"limit"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].ID != wh.ID {
		t.Fatalf("unexpected root list: %+v", listResp)
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations?view=tree", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("tree list: got %d %s", rec.Code, rec.Body.String())
	}
	var treeResp struct {
		Items []domain.LocationNode `json:"items"`
		Total int                   `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &treeResp); err != nil {
		t.Fatalf("unmarshal tree: %v", err)
	}
	if treeResp.Total != 2 || len(treeResp.Items) != 1 || len(treeResp.Items[0].Children) != 1 {
		t.Fatalf("unexpected tree response: %+v", treeResp)
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations/lookup", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("empty lookup: got (%d, %s)", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations/lookup?qrToken="+bin.QRToken+"&rfidEpc=e280http01", rdrTok, ws1.String(), "")
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("ambiguous lookup: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations/lookup?qrToken="+bin.QRToken, rdrTok, ws1.String(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("lookup qrToken: got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Empty PATCH fails (400); PATCH clears parentId & rfidEpc and enforces expectedVersion (409).
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/locations/"+bin.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("empty patch: got (%d, %s)", rec.Code, rec.Body.String())
	}

	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/locations/"+bin.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"parentId":null,"rfidEpc":null,"status":"inactive"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch bin: got %d %s", rec.Code, rec.Body.String())
	}
	var patched domain.Location
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatalf("unmarshal patched: %v", err)
	}
	if patched.Version != 2 || patched.ParentID != nil || patched.RFIDEPC != nil || patched.Status != domain.StatusInactive {
		t.Fatalf("unexpected patched bin: %+v", patched)
	}

	// Inactive location is excluded from lookup -> 404 NOT_FOUND.
	rec = doJSONReq(t, h.server, http.MethodGet, "/v1/locations/lookup?qrToken="+bin.QRToken, rdrTok, ws1.String(), "")
	if rec.Code != http.StatusNotFound || decodeAPIErrorCode(t, rec) != httputil.CodeNotFound {
		t.Fatalf("inactive lookup: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// Stale expectedVersion -> 409 VERSION_CONFLICT.
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/locations/"+bin.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":1,"name":"Stale"}`)
	if rec.Code != http.StatusConflict || decodeAPIErrorCode(t, rec) != httputil.CodeVersionConflict {
		t.Fatalf("stale patch: got (%d, %s)", rec.Code, rec.Body.String())
	}

	// Explicit null on non-nullable field -> 400 VALIDATION_ERROR.
	rec = doJSONReq(t, h.server, http.MethodPatch, "/v1/locations/"+bin.ID.String(), mgrTok, ws1.String(),
		`{"expectedVersion":2,"name":null}`)
	if rec.Code != http.StatusBadRequest || decodeAPIErrorCode(t, rec) != httputil.CodeValidationError {
		t.Fatalf("null name patch: got (%d, %s)", rec.Code, rec.Body.String())
	}
}
