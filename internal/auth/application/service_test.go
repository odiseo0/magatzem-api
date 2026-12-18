package application_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/odiseo0/magatzem-api/internal/auth/application"
	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	authhttp "github.com/odiseo0/magatzem-api/internal/auth/http"
	"github.com/odiseo0/magatzem-api/internal/auth/oidc"
	"github.com/odiseo0/magatzem-api/internal/auth/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/migrations"
)

func openAuthTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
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

func mustUUIDv7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

type authentikFixture struct {
	server        *httptest.Server
	issuer        string
	audience      string
	priv          *rsa.PrivateKey
	kid           string
	userInfoCalls atomic.Int64
	mu            sync.RWMutex
	userInfoBySub map[string]map[string]any
}

func newAuthentikFixture(t *testing.T) *authentikFixture {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	f := &authentikFixture{
		audience:      "magatzem-desktop",
		priv:          priv,
		kid:           "authentik-key-1",
		userInfoBySub: make(map[string]map[string]any),
	}

	eBytes := []byte{1, 0, 1}
	jwk := map[string]any{
		"kty": "RSA",
		"use": "sig",
		"alg": "RS256",
		"kid": f.kid,
		"n":   base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(eBytes),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /application/o/magatzem/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":            f.issuer,
			"jwks_uri":          f.issuer + "jwks/",
			"userinfo_endpoint": f.issuer + "userinfo/",
		})
	})
	mux.HandleFunc("GET /application/o/magatzem/jwks/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{jwk}})
	})
	mux.HandleFunc("GET /application/o/magatzem/userinfo/", func(w http.ResponseWriter, r *http.Request) {
		f.userInfoCalls.Add(1)
		authz := r.Header.Get("Authorization")
		if !strings.HasPrefix(authz, "Bearer ") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tok := strings.TrimPrefix(authz, "Bearer ")
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var tokClaims struct {
			Sub string `json:"sub"`
		}
		if err := json.Unmarshal(claimsRaw, &tokClaims); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		f.mu.RLock()
		ui, ok := f.userInfoBySub[tokClaims.Sub]
		f.mu.RUnlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ui)
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	f.issuer = f.server.URL + "/application/o/magatzem/"
	return f
}

func (f *authentikFixture) setUserInfo(sub, email string, verified bool, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.userInfoBySub[sub] = map[string]any{
		"sub":            sub,
		"email":          email,
		"email_verified": verified,
		"name":           name,
	}
}

func (f *authentikFixture) signToken(t *testing.T, sub, email string, emailVerified bool, name string, now time.Time) string {
	t.Helper()
	hdrRaw, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "at+jwt", "kid": f.kid})
	claims := map[string]any{
		"iss": f.issuer,
		"aud": f.audience,
		"sub": sub,
		"iat": now.Unix(),
		"exp": now.Add(15 * time.Minute).Unix(),
	}
	if email != "" {
		claims["email"] = email
		claims["email_verified"] = emailVerified
	}
	if name != "" {
		claims["name"] = name
	}
	claimsRaw, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdrRaw) + "." + base64.RawURLEncoding.EncodeToString(claimsRaw)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign rsa: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthentikJITProvisioningStockAccessTokenAndMeEndpoint(t *testing.T) {
	pool, ctx := openAuthTestPool(t)
	now := time.Now().UTC().Truncate(time.Second)
	fix := newAuthentikFixture(t)

	verifier, err := oidc.NewVerifier(oidc.Config{
		IssuerURL: fix.issuer,
		Audience:  fix.audience,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	pubCfg := domain.AuthPublicConfig{
		Provider:  "authentik",
		IssuerURL: fix.issuer,
		Audience:  fix.audience,
		ClientID:  "magatzem-pkce-client",
	}
	svc := application.NewService(pool, repository.NewPostgresRepository(), verifier, pubCfg)
	svc.WithClock(func() time.Time { return now })

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	authMw := httputil.Auth(svc, logger)
	mux := http.NewServeMux()
	authhttp.NewHandler(svc, authMw, logger).RegisterRoutes(mux)
	server := httputil.Chain(mux, httputil.RequestID, httputil.StructuredLogger(logger), httputil.RecoverPanic(logger))

	prelinkedID := mustUUIDv7(t)
	unverifiedTargetID := mustUUIDv7(t)
	disabledID := mustUUIDv7(t)
	wsID := mustUUIDv7(t)

	const jitSub = "authk-jit-concurrent-sub"
	const jitEmail = "jit-concurrent@magatzem.test"
	const stockSub = "authk-stock-no-email-sub"
	const stockEmail = "stock-authentik@magatzem.test"
	const preEmail = "preexisting@magatzem.test"
	const unverifiedEmail = "unverified-existing@magatzem.test"

	fix.setUserInfo(stockSub, stockEmail, true, "Operario Authentik Stock")

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspace_members WHERE workspace_id = $1`, wsID)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspaces WHERE id = $1`, wsID)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.users WHERE id = ANY($1) OR email = ANY($2)`,
			[]uuid.UUID{prelinkedID, unverifiedTargetID, disabledID},
			[]string{jitEmail, stockEmail},
		)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, NULL, NULL, $2, NULL, 'Preexisting Local', 'active'),
			($3, NULL, NULL, $4, NULL, 'Protected Account', 'active'),
			($5, $6, 'authk-disabled-sub', 'disabled-oidc@magatzem.test', NULL, 'Disabled OIDC', 'disabled')
	`, prelinkedID, preEmail, unverifiedTargetID, unverifiedEmail, disabledID, fix.issuer); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Almacen OIDC', 'America/Caracas', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read)
		VALUES ($1, $2, $3, 'member', 'granted')
	`, mustUUIDv7(t), wsID, prelinkedID); err != nil {
		t.Fatalf("seed member: %v", err)
	}

	// 1. GET /v1/auth/config exposes public Authentik settings with Cache-Control: no-store.
	cfgRec := httptest.NewRecorder()
	server.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodGet, "/v1/auth/config", nil))
	if cfgRec.Code != http.StatusOK || cfgRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /v1/auth/config status=%d cache=%q body=%s", cfgRec.Code, cfgRec.Header().Get("Cache-Control"), cfgRec.Body.String())
	}
	var gotCfg domain.AuthPublicConfig
	if err := json.NewDecoder(cfgRec.Body).Decode(&gotCfg); err != nil {
		t.Fatalf("decode /v1/auth/config: %v", err)
	}
	if gotCfg.Provider != "authentik" || gotCfg.IssuerURL != fix.issuer || gotCfg.Audience != fix.audience || gotCfg.ClientID != "magatzem-pkce-client" {
		t.Fatalf("unexpected /v1/auth/config payload: %+v", gotCfg)
	}

	// 2. Concurrent JIT provisioning on first request produces one UUIDv7 row.
	jitJWT := fix.signToken(t, jitSub, jitEmail, true, "Operario JIT", now)
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids []uuid.UUID
	)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := svc.AuthenticateBearer(ctx, jitJWT)
			if err != nil {
				t.Errorf("concurrent JIT AuthenticateBearer: %v", err)
				return
			}
			mu.Lock()
			ids = append(ids, p.UserID)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(ids) != 5 {
		t.Fatalf("expected 5 successful JIT authentications, got %d", len(ids))
	}
	for _, id := range ids {
		if id != ids[0] || id.Version() != 7 {
			t.Fatalf("inconsistent or non-v7 JIT user ID: %s vs %s", id, ids[0])
		}
	}

	// 3. Stock Authentik access token WITHOUT email/name falls back to /userinfo/ once on JIT,
	// then hits fast path on subsequent requests with 0 /userinfo/ HTTP calls.
	stockJWT := fix.signToken(t, stockSub, "", false, "", now)
	uiBefore := fix.userInfoCalls.Load()
	stockPrincipal1, err := svc.AuthenticateBearer(ctx, stockJWT)
	if err != nil {
		t.Fatalf("stock Authentik first auth (via /userinfo/): %v", err)
	}
	if fix.userInfoCalls.Load() != uiBefore+1 {
		t.Fatalf("expected 1 /userinfo/ call on first stock Authentik JIT, got %d", fix.userInfoCalls.Load()-uiBefore)
	}
	stockPrincipal2, err := svc.AuthenticateBearer(ctx, stockJWT)
	if err != nil {
		t.Fatalf("stock Authentik second auth (fast path): %v", err)
	}
	if stockPrincipal2.UserID != stockPrincipal1.UserID || fix.userInfoCalls.Load() != uiBefore+1 {
		t.Fatalf("expected fast path without extra /userinfo/ call: p1=%s p2=%s calls=%d", stockPrincipal1.UserID, stockPrincipal2.UserID, fix.userInfoCalls.Load()-uiBefore)
	}

	// GET /v1/auth/me for newly JIT-provisioned user returns profile with empty workspaces slice [].
	meReq := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+stockJWT)
	meRec := httptest.NewRecorder()
	server.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK || meRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /v1/auth/me JIT status=%d cache=%q body=%s", meRec.Code, meRec.Header().Get("Cache-Control"), meRec.Body.String())
	}
	var stockProfile domain.UserProfile
	if err := json.NewDecoder(meRec.Body).Decode(&stockProfile); err != nil {
		t.Fatalf("decode /v1/auth/me: %v", err)
	}
	if stockProfile.UserID != stockPrincipal1.UserID || stockProfile.Email != stockEmail || stockProfile.FullName != "Operario Authentik Stock" || len(stockProfile.Workspaces) != 0 {
		t.Fatalf("unexpected stock JIT profile: %+v", stockProfile)
	}

	// 4. Verified email links cleanly onto existing unlinked active user and /v1/auth/me returns workspace membership.
	preJWT := fix.signToken(t, "authk-prelinked-sub", preEmail, true, "Usuario Vinculado", now)
	preMeReq := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	preMeReq.Header.Set("Authorization", "Bearer "+preJWT)
	preMeRec := httptest.NewRecorder()
	server.ServeHTTP(preMeRec, preMeReq)
	if preMeRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/auth/me prelinked status=%d body=%s", preMeRec.Code, preMeRec.Body.String())
	}
	var preProfile domain.UserProfile
	if err := json.NewDecoder(preMeRec.Body).Decode(&preProfile); err != nil {
		t.Fatalf("decode prelinked profile: %v", err)
	}
	if preProfile.UserID != prelinkedID || len(preProfile.Workspaces) != 1 || preProfile.Workspaces[0].WorkspaceID != wsID {
		t.Fatalf("unexpected prelinked profile: %+v", preProfile)
	}

	// 5. Unverified email MUST NOT hijack an existing email account; disabled user & garbage non-mgz_it token return ErrInvalidToken.
	unverifiedJWT := fix.signToken(t, "authk-hijack-sub", unverifiedEmail, false, "Attacker", now)
	if _, err := svc.AuthenticateBearer(ctx, unverifiedJWT); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("unverified email takeover should fail with ErrInvalidToken, got %v", err)
	}
	disabledJWT := fix.signToken(t, "authk-disabled-sub", "disabled-oidc@magatzem.test", true, "Disabled", now)
	if _, err := svc.AuthenticateBearer(ctx, disabledJWT); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("disabled OIDC user should fail with ErrInvalidToken, got %v", err)
	}
	if _, err := svc.AuthenticateBearer(ctx, "garbage-bearer-without-dots"); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("garbage bearer token should return ErrInvalidToken, got %v", err)
	}

	// 6. Nil service in authhttp.NewHandler returns 500 cleanly without panicking.
	nilMux := http.NewServeMux()
	authhttp.NewHandler(nil, nil, logger).RegisterRoutes(nilMux)
	nilCfgRec := httptest.NewRecorder()
	nilMux.ServeHTTP(nilCfgRec, httptest.NewRequest(http.MethodGet, "/v1/auth/config", nil))
	if nilCfgRec.Code != http.StatusInternalServerError {
		t.Fatalf("nil service /v1/auth/config status=%d, want 500", nilCfgRec.Code)
	}

	if strings.Contains(logBuf.String(), jitJWT) || strings.Contains(logBuf.String(), stockJWT) || strings.Contains(logBuf.String(), preJWT) {
		t.Fatalf("raw JWT leaked into logs: %s", logBuf.String())
	}
}

func TestIntegrationTokenAuthThrottleAndForbiddenOnMeEndpoint(t *testing.T) {
	pool, ctx := openAuthTestPool(t)
	now := time.Now().UTC().Truncate(time.Second)
	fix := newAuthentikFixture(t)
	verifier, err := oidc.NewVerifier(oidc.Config{IssuerURL: fix.issuer, Audience: fix.audience})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	svc := application.NewService(pool, repository.NewPostgresRepository(), verifier, domain.AuthPublicConfig{
		Provider: "authentik", IssuerURL: fix.issuer, Audience: fix.audience,
	})
	svc.WithClock(func() time.Time { return now })

	mux := http.NewServeMux()
	authhttp.NewHandler(svc, httputil.Auth(svc, nil), nil).RegisterRoutes(mux)
	server := httputil.Chain(mux, httputil.RequestID)

	userID := mustUUIDv7(t)
	activeWS := mustUUIDv7(t)
	archivedWS := mustUUIDv7(t)
	tokActiveID := mustUUIDv7(t)
	tokArchivedID := mustUUIDv7(t)

	rawActive, hashActive, err := domain.GenerateOpaqueToken("mgz_it_")
	if err != nil {
		t.Fatalf("GenerateOpaqueToken: %v", err)
	}
	rawArchived, hashArchived, err := domain.GenerateOpaqueToken("mgz_it_")
	if err != nil {
		t.Fatalf("GenerateOpaqueToken: %v", err)
	}

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.integration_tokens WHERE id = ANY($1)`, []uuid.UUID{tokActiveID, tokArchivedID})
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspaces WHERE id = ANY($1)`, []uuid.UUID{activeWS, archivedWS})
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES ($1, $2, 'sub-tok-owner', 'tokowner@magatzem.test', NULL, 'Token Owner', 'active')
	`, userID, fix.issuer); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency, status)
		VALUES ($1, 'Active WS', 'UTC', 'USD', 'active'),
		       ($2, 'Archived WS', 'UTC', 'USD', 'archived')
	`, activeWS, archivedWS); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens
			(id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES
			($1, $2, 'RFID Gate', $3, $4, ARRAY['rfid:ingest']::text[], 'active', $5),
			($6, $7, 'Old Gate', $8, $9, ARRAY['rfid:ingest']::text[], 'active', $5)
	`, tokActiveID, activeWS, rawActive[:12], hashActive, userID, tokArchivedID, archivedWS, rawArchived[:12], hashArchived); err != nil {
		t.Fatalf("seed integration tokens: %v", err)
	}

	p, err := svc.AuthenticateBearer(ctx, rawActive)
	if err != nil {
		t.Fatalf("AuthenticateBearer integration token: %v", err)
	}
	if p.Kind != domain.PrincipalIntegrationToken || p.WorkspaceID != activeWS || !p.HasScope("rfid:ingest") {
		t.Fatalf("unexpected integration token principal: %+v", p)
	}

	// Integration token rejected on GET /v1/auth/me with 403 FORBIDDEN_PERMISSION.
	meReq := httptest.NewRequest(http.MethodGet, "/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+rawActive)
	meRec := httptest.NewRecorder()
	server.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusForbidden {
		t.Fatalf("integration token on GET /v1/auth/me status=%d, want 403", meRec.Code)
	}

	// Verify last_used_at throttled within 1 minute and updated after >1 minute.
	var firstUsed time.Time
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM magatzem.integration_tokens WHERE id = $1`, tokActiveID).Scan(&firstUsed); err != nil {
		t.Fatalf("query last_used_at: %v", err)
	}
	svc.WithClock(func() time.Time { return now.Add(30 * time.Second) })
	if _, err := svc.AuthenticateBearer(ctx, rawActive); err != nil {
		t.Fatalf("second auth within 1m: %v", err)
	}
	var secondUsed time.Time
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM magatzem.integration_tokens WHERE id = $1`, tokActiveID).Scan(&secondUsed); err != nil {
		t.Fatalf("query last_used_at after 30s: %v", err)
	}
	if !secondUsed.Equal(firstUsed) {
		t.Fatalf("expected last_used_at throttled within 1m: %v vs %v", secondUsed, firstUsed)
	}
	svc.WithClock(func() time.Time { return now.Add(65 * time.Second) })
	if _, err := svc.AuthenticateBearer(ctx, rawActive); err != nil {
		t.Fatalf("third auth after 1m: %v", err)
	}
	var thirdUsed time.Time
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM magatzem.integration_tokens WHERE id = $1`, tokActiveID).Scan(&thirdUsed); err != nil {
		t.Fatalf("query last_used_at after 65s: %v", err)
	}
	if !thirdUsed.After(firstUsed) {
		t.Fatalf("expected last_used_at advance after 65s: %v vs %v", thirdUsed, firstUsed)
	}

	// Token in archived workspace is rejected.
	if _, err := svc.AuthenticateBearer(ctx, rawArchived); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("archived workspace token: got %v, want ErrInvalidToken", err)
	}
}
