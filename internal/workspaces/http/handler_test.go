package wshttp_test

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
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authapp "github.com/odiseo0/magatzem-api/internal/auth/application"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/auth/oidc"
	authrepo "github.com/odiseo0/magatzem-api/internal/auth/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	"github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	wshttp "github.com/odiseo0/magatzem-api/internal/workspaces/http"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
	"github.com/odiseo0/magatzem-api/migrations"
)

func openHTTPTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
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

func TestWorkspacesHTTPEndpointsAndRBACIsolation(t *testing.T) {
	pool, ctx := openHTTPTestPool(t)
	now := time.Now().UTC().Truncate(time.Second)

	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	const oidcAud = "magatzem-http-test"
	const oidcKid = "ws-test-k1"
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
	authSvc := authapp.NewService(pool, authrepo.NewPostgresRepository(), verifier, authdomain.AuthPublicConfig{
		Provider: "authentik", IssuerURL: issuerURL, Audience: oidcAud,
	})
	authSvc.WithClock(func() time.Time { return now })
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditrepo.NewPostgresRepository())
	wsSvc.WithClock(func() time.Time { return now })

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	mux := http.NewServeMux()
	authMw := httputil.Auth(authSvc, logger)
	wshttp.NewHandler(wsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	server := httputil.Chain(mux, httputil.RequestID, httputil.StructuredLogger(logger), httputil.RecoverPanic(logger))

	ownerID := mustV7(t)
	memberID := mustV7(t)
	ws1 := mustV7(t)
	ws2 := mustV7(t)

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		wsList := []uuid.UUID{ws1, ws2}
		userList := []uuid.UUID{ownerID, memberID}
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.audit_events WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.sync_change_log WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.integration_tokens WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspace_members WHERE workspace_id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspaces WHERE id = ANY($1)`, wsList)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.users WHERE id = ANY($1)`, userList)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES ($1, $2, 'sub-owner-http', 'owner-http@magatzem.test', NULL, 'Owner HTTP', 'active'),
		       ($3, $2, 'sub-member-http', 'member-http@magatzem.test', NULL, 'Member HTTP', 'active')
	`, ownerID, issuerURL, memberID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Almacen Principal', 'America/Caracas', 'USD'),
		       ($2, 'Almacen Ajeno', 'UTC', 'EUR')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($4, $2, $5, 'member', 'granted', 'none', 'none', 'none')
	`, mustV7(t), ws1, ownerID, mustV7(t), memberID); err != nil {
		t.Fatalf("seed members: %v", err)
	}

	signOIDC := func(sub, email, name string) string {
		hRaw, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "at+jwt", "kid": oidcKid})
		cRaw, _ := json.Marshal(map[string]any{
			"iss": issuerURL, "aud": oidcAud, "sub": sub, "email": email, "email_verified": true, "name": name,
			"iat": now.Unix(), "exp": now.Add(15 * time.Minute).Unix(),
		})
		in := base64.RawURLEncoding.EncodeToString(hRaw) + "." + base64.RawURLEncoding.EncodeToString(cRaw)
		sum := sha256.Sum256([]byte(in))
		sig, signErr := rsa.SignPKCS1v15(rand.Reader, rsaPriv, crypto.SHA256, sum[:])
		if signErr != nil {
			t.Fatalf("sign oidc jwt: %v", signErr)
		}
		return in + "." + base64.RawURLEncoding.EncodeToString(sig)
	}
	ownerJWT := signOIDC("sub-owner-http", "owner-http@magatzem.test", "Owner HTTP")
	memberJWT := signOIDC("sub-member-http", "member-http@magatzem.test", "Member HTTP")

	doReq := func(method, path, jwt, wsHeader, body string) *httptest.ResponseRecorder {
		var reader *strings.Reader
		if body != "" {
			reader = strings.NewReader(body)
		} else {
			reader = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, reader)
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		if wsHeader != "" {
			req.Header.Set("X-Workspace-Id", wsHeader)
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /v1/workspaces/current returns camelCase context with Cache-Control: no-store.
	curRec := doReq(http.MethodGet, "/v1/workspaces/current", memberJWT, ws1.String(), "")
	if curRec.Code != http.StatusOK || curRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /v1/workspaces/current status=%d cache=%q body=%s", curRec.Code, curRec.Header().Get("Cache-Control"), curRec.Body.String())
	}
	var wsCtx domain.WorkspaceContext
	if err := json.NewDecoder(curRec.Body).Decode(&wsCtx); err != nil {
		t.Fatalf("decode workspace context: %v", err)
	}
	if wsCtx.TimeZone != "America/Caracas" || wsCtx.DefaultCurrency != "USD" || wsCtx.Role != "member" || wsCtx.Permissions.InventoryRead != "granted" {
		t.Fatalf("unexpected workspace context: %+v", wsCtx)
	}

	// 2. Cross-workspace X-Workspace-Id returns 403 FORBIDDEN_PERMISSION.
	crossRec := doReq(http.MethodGet, "/v1/workspaces/current", memberJWT, ws2.String(), "")
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("cross-workspace status = %d, want 403", crossRec.Code)
	}

	// 3. Non-owner member cannot list members or manage tokens -> 403 FORBIDDEN_PERMISSION; owner lists members -> 200 OK.
	if r := doReq(http.MethodGet, "/v1/workspace/members", memberJWT, ws1.String(), ""); r.Code != http.StatusForbidden {
		t.Fatalf("member GET /v1/workspace/members status = %d, want 403", r.Code)
	}
	if r := doReq(http.MethodPost, "/v1/integration-tokens", memberJWT, ws1.String(), `{"name":"X","scopes":["rfid:ingest"]}`); r.Code != http.StatusForbidden {
		t.Fatalf("member POST /v1/integration-tokens status = %d, want 403", r.Code)
	}
	ownerMembersRec := doReq(http.MethodGet, "/v1/workspace/members", ownerJWT, ws1.String(), "")
	if ownerMembersRec.Code != http.StatusOK || ownerMembersRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("owner GET /v1/workspace/members status=%d cache=%q body=%s", ownerMembersRec.Code, ownerMembersRec.Header().Get("Cache-Control"), ownerMembersRec.Body.String())
	}
	var membersList struct {
		Items []domain.Member `json:"items"`
	}
	if err := json.NewDecoder(ownerMembersRec.Body).Decode(&membersList); err != nil {
		t.Fatalf("decode members list: %v", err)
	}
	if len(membersList.Items) != 2 {
		t.Fatalf("owner GET /v1/workspace/members items = %d, want 2", len(membersList.Items))
	}

	// 4. Invalid path UUIDv7 returns 400 VALIDATION_ERROR; Owner updates member permissions -> 200 OK; stale expectedVersion -> 409 VERSION_CONFLICT.
	if r := doReq(http.MethodPut, "/v1/workspace/members/"+uuid.New().String()+"/permissions", ownerJWT, ws1.String(), `{}`); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid UUIDv7 userId PUT status = %d, want 400", r.Code)
	}
	permBody := `{"inventoryRead":"granted","inventoryUse":"granted","inventoryManage":"none","analyticsRead":"granted","expectedVersion":1}`
	putRec := doReq(http.MethodPut, "/v1/workspace/members/"+memberID.String()+"/permissions", ownerJWT, ws1.String(), permBody)
	if putRec.Code != http.StatusOK || putRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("PUT permissions status=%d cache=%q body=%s", putRec.Code, putRec.Header().Get("Cache-Control"), putRec.Body.String())
	}
	staleRec := doReq(http.MethodPut, "/v1/workspace/members/"+memberID.String()+"/permissions", ownerJWT, ws1.String(), permBody)
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("stale PUT permissions status = %d, want 409", staleRec.Code)
	}

	// 5. Past expiresAt rejected (400); invalid tokenId rejected (400); Owner creates integration token (201, no-store), lists without secret/hash, checks full WorkspaceContext, revokes (204).
	pastBody := `{"name":"Expired","scopes":["rfid:ingest"],"expiresAt":"2020-01-01T00:00:00Z"}`
	if r := doReq(http.MethodPost, "/v1/integration-tokens", ownerJWT, ws1.String(), pastBody); r.Code != http.StatusBadRequest {
		t.Fatalf("past expiresAt POST status = %d, want 400", r.Code)
	}
	if r := doReq(http.MethodDelete, "/v1/integration-tokens/"+uuid.New().String(), ownerJWT, ws1.String(), ""); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid UUIDv7 tokenId DELETE status = %d, want 400", r.Code)
	}

	createTokRec := doReq(http.MethodPost, "/v1/integration-tokens", ownerJWT, ws1.String(), `{"name":"Muelle UHF","scopes":["rfid:ingest","inventory:read"]}`)
	if createTokRec.Code != http.StatusCreated || createTokRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /v1/integration-tokens status=%d cache=%q body=%s", createTokRec.Code, createTokRec.Header().Get("Cache-Control"), createTokRec.Body.String())
	}
	var createdTok domain.CreatedIntegrationToken
	if err := json.NewDecoder(createTokRec.Body).Decode(&createdTok); err != nil {
		t.Fatalf("decode created token: %v", err)
	}
	if createdTok.Token == "" {
		t.Fatal("expected one-time plaintext token")
	}

	listTokRec := doReq(http.MethodGet, "/v1/integration-tokens", ownerJWT, ws1.String(), "")
	if listTokRec.Code != http.StatusOK || listTokRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /v1/integration-tokens status=%d cache=%q", listTokRec.Code, listTokRec.Header().Get("Cache-Control"))
	}
	listRaw := listTokRec.Body.String()
	if strings.Contains(listRaw, createdTok.Token) || strings.Contains(listRaw, authdomain.SHA256Hex(createdTok.Token)) || strings.Contains(listRaw, "tokenHash") {
		t.Fatalf("GET /v1/integration-tokens exposed secret or hash: %s", listRaw)
	}

	// Integration token on scoped route gets full WorkspaceContext (TimeZone/DefaultCurrency) through Auth + WorkspaceRBAC.
	scopedMux := http.NewServeMux()
	scopedMux.Handle("POST /v1/rfid/test", httputil.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wsCtx, ok := httputil.WorkspaceContextFromContext(r.Context())
			if !ok {
				t.Fatal("expected WorkspaceContext in request context")
			}
			httputil.WriteJSON(w, http.StatusOK, wsCtx)
		}),
		authMw,
		httputil.WorkspaceRBAC(wsSvc, domain.AccessRequirement{IntegrationScope: domain.ScopeRFIDIngest}, logger),
	))
	scopedReq := httptest.NewRequest(http.MethodPost, "/v1/rfid/test", nil)
	scopedReq.Header.Set("Authorization", "Bearer "+createdTok.Token)
	scopedReq.Header.Set("X-Workspace-Id", ws1.String())
	scopedRec := httptest.NewRecorder()
	scopedMux.ServeHTTP(scopedRec, scopedReq)
	if scopedRec.Code != http.StatusOK {
		t.Fatalf("scoped integration token status = %d, body = %s", scopedRec.Code, scopedRec.Body.String())
	}
	var tokCtx domain.WorkspaceContext
	if err := json.NewDecoder(scopedRec.Body).Decode(&tokCtx); err != nil {
		t.Fatalf("decode integration token workspace context: %v", err)
	}
	if tokCtx.TimeZone != "America/Caracas" || tokCtx.DefaultCurrency != "USD" || tokCtx.Name != "Almacen Principal" {
		t.Fatalf("incomplete integration token WorkspaceContext: %+v", tokCtx)
	}

	// Using external integration token on owner-only route returns 403 FORBIDDEN_PERMISSION.
	if r := doReq(http.MethodGet, "/v1/workspace/members", createdTok.Token, ws1.String(), ""); r.Code != http.StatusForbidden {
		t.Fatalf("integration token on owner-only route status = %d, want 403", r.Code)
	}

	delRec := doReq(http.MethodDelete, "/v1/integration-tokens/"+createdTok.ID.String(), ownerJWT, ws1.String(), "")
	if delRec.Code != http.StatusNoContent || delRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("DELETE /v1/integration-tokens status=%d cache=%q, want 204 no-store", delRec.Code, delRec.Header().Get("Cache-Control"))
	}

	// Revoked integration token fails closed at Auth middleware (401 UNAUTHORIZED).
	if r := doReq(http.MethodGet, "/v1/workspaces/current", createdTok.Token, ws1.String(), ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("revoked integration token status = %d, want 401", r.Code)
	}

	// Nil authMw in NewHandler fails closed with 500 instead of panicking on RegisterRoutes.
	nilAuthMux := http.NewServeMux()
	wshttp.NewHandler(wsSvc, nil, wsSvc, logger).RegisterRoutes(nilAuthMux)
	nilAuthRec := httptest.NewRecorder()
	nilAuthMux.ServeHTTP(nilAuthRec, httptest.NewRequest(http.MethodGet, "/v1/workspaces/current", nil))
	if nilAuthRec.Code != http.StatusInternalServerError {
		t.Fatalf("nil authMw status = %d, want 500", nilAuthRec.Code)
	}

	// Structured logs must never expose raw JWTs or raw integration token secrets.
	logged := logBuf.String()
	if strings.Contains(logged, ownerJWT) || strings.Contains(logged, memberJWT) || strings.Contains(logged, createdTok.Token) {
		t.Fatalf("sensitive token leaked in slog output: %s", logged)
	}
}
