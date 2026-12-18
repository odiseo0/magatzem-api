package application_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/odiseo0/magatzem-api/internal/auth/application"
	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	authhttp "github.com/odiseo0/magatzem-api/internal/auth/http"
	"github.com/odiseo0/magatzem-api/internal/auth/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/migrations"
)

func openAuthTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	cfg, err := config.LoadDatabase()
	if err != nil {
		t.Fatalf("LoadDatabase: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	pool, err := db.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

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

func TestPasswordHashAndJWTUnit(t *testing.T) {
	hash, err := domain.HashPassword("S3cur3-Almacen!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	ok, err := domain.VerifyPassword("S3cur3-Almacen!", hash)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword valid = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = domain.VerifyPassword("wrong-pass", hash)
	if err != nil || ok {
		t.Fatalf("VerifyPassword wrong = (%v, %v), want (false, nil)", ok, err)
	}

	secret := []byte("0123456789abcdef0123456789abcdef")
	uid := mustV7(t)
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

	tok, err := domain.IssueAccessToken(secret, uid, 15*time.Minute, now)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	gotUID, err := domain.VerifyAccessToken(secret, tok, now.Add(5*time.Minute))
	if err != nil || gotUID != uid {
		t.Fatalf("VerifyAccessToken = (%s, %v), want %s", gotUID, err, uid)
	}

	if _, err := domain.VerifyAccessToken(secret, tok, now.Add(15*time.Minute)); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for expired JWT, got %v", err)
	}

	// Tamper signature.
	parts := strings.Split(tok, ".")
	if _, err := domain.VerifyAccessToken(secret, parts[0]+"."+parts[1]+".invalid", now); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for tampered sig, got %v", err)
	}

	// Reject alg=none attack.
	noneHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	if _, err := domain.VerifyAccessToken(secret, noneHdr+"."+parts[1]+".", now); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for alg=none, got %v", err)
	}

	// Reject non-UUIDv7 sub.
	if _, err := domain.IssueAccessToken(secret, uuid.New(), time.Minute, now); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for UUIDv4 user id, got %v", err)
	}

	// Reject malformed PHC hashes (non-empty prefix, trailing version suffix, duplicate params).
	badPHCs := []string{
		"junk$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19junk$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=65536,m=1,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	}
	for _, bad := range badPHCs {
		if ok, err := domain.VerifyPassword("S3cur3-Almacen!", bad); ok || err == nil {
			t.Fatalf("expected rejection for malformed PHC %q, got (%v, %v)", bad, ok, err)
		}
	}

	// Reject oversized password, oversized JWT, and JWT missing iat/nbf.
	if _, err := domain.HashPassword(strings.Repeat("x", domain.MaxPasswordBytes+1)); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for oversized password, got %v", err)
	}
	if ok, err := domain.VerifyPassword(strings.Repeat("x", domain.MaxPasswordBytes+1), hash); ok || err != nil {
		t.Fatalf("expected (false, nil) for oversized password verify, got (%v, %v)", ok, err)
	}
	if _, err := domain.VerifyAccessToken(secret, strings.Repeat("a", domain.MaxBearerTokenBytes+1), now); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for oversized JWT, got %v", err)
	}
	noNbfClaims := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"magatzem-api","sub":"` + uid.String() + `","exp":` + "1900000000" + `}`))
	if _, err := domain.VerifyAccessToken(secret, parts[0]+"."+noNbfClaims+"."+parts[2], now); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for JWT missing iat/nbf, got %v", err)
	}
}

func TestLoginAndRefreshRotationIntegrationAndHTTP(t *testing.T) {
	pool, ctx := openAuthTestPool(t)
	repo := repository.NewPostgresRepository()
	secret := []byte("integration-test-jwt-secret-32bytes")

	currentNow := time.Date(2026, 12, 18, 0, 10, 0, 0, time.UTC)
	svc := application.NewService(pool, repo, secret, 15*time.Minute, 24*time.Hour)
	svc.WithClock(func() time.Time { return currentNow })

	activeID := mustV7(t)
	disabledID := mustV7(t)
	activeHash, err := domain.HashPassword("ClaveSegura#2026")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.refresh_tokens WHERE user_id = ANY($1)`, []uuid.UUID{activeID, disabledID})
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.users WHERE id = ANY($1)`, []uuid.UUID{activeID, disabledID})
	})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, password_hash, full_name, status)
		VALUES ($1, 'Operario@Magatzem.Test', $2, 'Operario Activo', 'active'),
		       ($3, 'Baja@Magatzem.Test', $2, 'Operario Baja', 'disabled')
	`, activeID, activeHash, disabledID); err != nil {
		t.Fatalf("seed users: %v", err)
	}

	// Wrong password & unknown email & disabled user all yield ErrInvalidCredentials.
	if _, err := svc.Login(ctx, "operario@magatzem.test", "wrong"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("wrong password: got %v, want ErrInvalidCredentials", err)
	}
	if _, err := svc.Login(ctx, "nobody@magatzem.test", "ClaveSegura#2026"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("unknown email: got %v, want ErrInvalidCredentials", err)
	}
	if _, err := svc.Login(ctx, "baja@magatzem.test", "ClaveSegura#2026"); !errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("disabled user: got %v, want ErrInvalidCredentials", err)
	}

	// Successful case-insensitive login + HTTP handler test.
	var logBuf bytes.Buffer
	handlerLogger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	mux := http.NewServeMux()
	authhttp.NewHandler(svc, handlerLogger).RegisterRoutes(mux)
	handler := httputil.Chain(mux, httputil.RequestID)

	// Validation error returns clean message without internal ErrValidation prefix and includes no-store.
	badValReq := httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(`{"email":"","password":""}`))
	badValRec := httptest.NewRecorder()
	handler.ServeHTTP(badValRec, badValReq)
	if badValRec.Code != http.StatusBadRequest || badValRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("bad validation response: code=%d cache=%q", badValRec.Code, badValRec.Header().Get("Cache-Control"))
	}
	var badValEnv httputil.ErrorEnvelope
	if err := json.NewDecoder(badValRec.Body).Decode(&badValEnv); err != nil {
		t.Fatalf("decode validation error: %v", err)
	}
	if strings.Contains(badValEnv.Error.Message, "validation error:") {
		t.Fatalf("internal prefix leaked in validation message: %q", badValEnv.Error.Message)
	}

	loginReq := httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(`{"email":" operario@magatzem.test ","password":"ClaveSegura#2026"}`))
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)

	if loginRec.Code != http.StatusOK {
		t.Fatalf("HTTP login status = %d, body = %s", loginRec.Code, loginRec.Body.String())
	}
	if loginRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", loginRec.Header().Get("Cache-Control"))
	}

	var pair1 domain.TokenPair
	if err := json.NewDecoder(loginRec.Body).Decode(&pair1); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if pair1.AccessToken == "" || pair1.RefreshToken == "" || pair1.TokenType != "Bearer" {
		t.Fatalf("unexpected token pair: %+v", pair1)
	}
	subID, err := domain.VerifyAccessToken(secret, pair1.AccessToken, currentNow)
	if err != nil || subID != activeID {
		t.Fatalf("VerifyAccessToken = (%s, %v), want %s", subID, err, activeID)
	}

	// Rotate refresh token via HTTP.
	currentNow = currentNow.Add(10 * time.Minute)
	refreshBody, _ := json.Marshal(map[string]string{"refreshToken": pair1.RefreshToken})
	refreshReq := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", bytes.NewReader(refreshBody))
	refreshRec := httptest.NewRecorder()
	handler.ServeHTTP(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("HTTP refresh status = %d, body = %s", refreshRec.Code, refreshRec.Body.String())
	}
	var pair2 domain.TokenPair
	if err := json.NewDecoder(refreshRec.Body).Decode(&pair2); err != nil {
		t.Fatalf("decode refresh response: %v", err)
	}
	if pair2.RefreshToken == pair1.RefreshToken {
		t.Fatal("expected rotated refresh token to differ from original")
	}

	// Reusing the already-rotated old refresh token must fail with 401 UNAUTHORIZED
	// AND revoke the user's active rotated child token (RFC 9700 replay defense).
	reuseReq := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", bytes.NewReader(refreshBody))
	reuseRec := httptest.NewRecorder()
	handler.ServeHTTP(reuseRec, reuseReq)
	if reuseRec.Code != http.StatusUnauthorized {
		t.Fatalf("reused refresh status = %d, want 401", reuseRec.Code)
	}
	var errEnv httputil.ErrorEnvelope
	if err := json.NewDecoder(reuseRec.Body).Decode(&errEnv); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if errEnv.Error.Code != httputil.CodeUnauthorized || errEnv.Error.RequestID == "" {
		t.Fatalf("unexpected error envelope: %+v", errEnv)
	}
	if _, err := svc.Refresh(ctx, pair2.RefreshToken); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected child token pair2 to be revoked on replay, got %v", err)
	}

	// Concurrent refresh race on a fresh token: strictly 1 succeeds and 1 receives ErrInvalidToken.
	racePair, err := svc.Login(ctx, "operario@magatzem.test", "ClaveSegura#2026")
	if err != nil {
		t.Fatalf("race login: %v", err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.Refresh(ctx, racePair.RefreshToken)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var okCount, invalidCount int
	for rErr := range results {
		switch {
		case rErr == nil:
			okCount++
		case errors.Is(rErr, domain.ErrInvalidToken):
			invalidCount++
		default:
			t.Fatalf("unexpected concurrent refresh error: %v", rErr)
		}
	}
	if okCount != 1 || invalidCount != 1 {
		t.Fatalf("concurrent refresh race: ok=%d invalid=%d, want 1 and 1", okCount, invalidCount)
	}

	// Expired refresh token fails.
	freshPair, err := svc.Login(ctx, "operario@magatzem.test", "ClaveSegura#2026")
	if err != nil {
		t.Fatalf("fresh login: %v", err)
	}
	currentNow = currentNow.Add(48 * time.Hour)
	if _, err := svc.Refresh(ctx, freshPair.RefreshToken); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expired refresh: got %v, want ErrInvalidToken", err)
	}

	// Disabling user invalidates refresh even before expiry.
	currentNow = time.Date(2026, 12, 18, 0, 25, 0, 0, time.UTC)
	pair3, err := svc.Login(ctx, "operario@magatzem.test", "ClaveSegura#2026")
	if err != nil {
		t.Fatalf("re-login: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE magatzem.users SET status = 'disabled' WHERE id = $1`, activeID); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if _, err := svc.Refresh(ctx, pair3.RefreshToken); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("refresh after disable: got %v, want ErrInvalidToken", err)
	}
}

func TestAuthenticateBearerIntegration(t *testing.T) {
	pool, ctx := openAuthTestPool(t)
	repo := repository.NewPostgresRepository()
	secret := []byte("integration-test-jwt-secret-32bytes")

	now := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC)
	svc := application.NewService(pool, repo, secret, 15*time.Minute, 24*time.Hour)
	svc.WithClock(func() time.Time { return now })

	userID := mustV7(t)
	wsID := mustV7(t)
	activeTokID := mustV7(t)
	revokedTokID := mustV7(t)
	expiredTokID := mustV7(t)

	rawActive, hashActive, err := domain.GenerateOpaqueToken("mgz_it_")
	if err != nil {
		t.Fatalf("GenerateOpaqueToken: %v", err)
	}
	rawRevoked, hashRevoked, err := domain.GenerateOpaqueToken("mgz_it_")
	if err != nil {
		t.Fatalf("GenerateOpaqueToken: %v", err)
	}
	rawExpired, hashExpired, err := domain.GenerateOpaqueToken("mgz_it_")
	if err != nil {
		t.Fatalf("GenerateOpaqueToken: %v", err)
	}

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.integration_tokens WHERE workspace_id = $1`, wsID)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.workspaces WHERE id = $1`, wsID)
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.users WHERE id = $1`, userID)
	})

	pwHash, err := domain.HashPassword("ClaveSegura#2026")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, password_hash, full_name, status)
		VALUES ($1, 'bearer@magatzem.test', $2, 'Bearer User', 'active')
	`, userID, pwHash); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name) VALUES ($1, 'WS Bearer')
	`, wsID); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens
			(id, workspace_id, name, token_prefix, token_hash, scopes, status, expires_at, created_by_user_id)
		VALUES
			($1, $2, 'Active Scanner', 'mgz_it_', $3, ARRAY['rfid:ingest','inventory:read']::text[], 'active', $4, $5),
			($6, $2, 'Revoked Scanner', 'mgz_it_', $7, ARRAY['rfid:ingest']::text[], 'revoked', NULL, $5),
			($8, $2, 'Expired Scanner', 'mgz_it_', $9, ARRAY['rfid:ingest']::text[], 'active', $10, $5)
	`, activeTokID, wsID, hashActive, now.Add(time.Hour), userID,
		revokedTokID, hashRevoked,
		expiredTokID, hashExpired, now.Add(-time.Minute)); err != nil {
		t.Fatalf("insert integration_tokens: %v", err)
	}

	// 1. Valid active user JWT.
	jwtTok, err := domain.IssueAccessToken(secret, userID, 15*time.Minute, now)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	pUser, err := svc.AuthenticateBearer(ctx, jwtTok)
	if err != nil || pUser.Kind != domain.PrincipalUser || pUser.UserID != userID {
		t.Fatalf("AuthenticateBearer user JWT = (%+v, %v)", pUser, err)
	}

	// 2. Valid active integration_token updates last_used_at, throttles within 1m, and updates again after >= 1m.
	pTok, err := svc.AuthenticateBearer(ctx, rawActive)
	if err != nil || pTok.Kind != domain.PrincipalIntegrationToken || pTok.WorkspaceID != wsID || !pTok.HasScope("rfid:ingest") {
		t.Fatalf("AuthenticateBearer integration_token = (%+v, %v)", pTok, err)
	}
	var lastUsed *time.Time
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM magatzem.integration_tokens WHERE id = $1`, activeTokID).Scan(&lastUsed); err != nil {
		t.Fatalf("query last_used_at: %v", err)
	}
	if lastUsed == nil || !lastUsed.Equal(now) {
		t.Fatalf("last_used_at = %v, want %v", lastUsed, now)
	}

	firstTouch := now
	now = firstTouch.Add(10 * time.Second)
	if _, err := svc.AuthenticateBearer(ctx, rawActive); err != nil {
		t.Fatalf("throttled AuthenticateBearer failed: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM magatzem.integration_tokens WHERE id = $1`, activeTokID).Scan(&lastUsed); err != nil {
		t.Fatalf("query last_used_at after 10s: %v", err)
	}
	if lastUsed == nil || !lastUsed.Equal(firstTouch) {
		t.Fatalf("expected throttled last_used_at=%v, got %v", firstTouch, lastUsed)
	}

	now = firstTouch.Add(2 * time.Minute)
	if _, err := svc.AuthenticateBearer(ctx, rawActive); err != nil {
		t.Fatalf("post-throttle AuthenticateBearer failed: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM magatzem.integration_tokens WHERE id = $1`, activeTokID).Scan(&lastUsed); err != nil {
		t.Fatalf("query last_used_at after 2m: %v", err)
	}
	if lastUsed == nil || !lastUsed.Equal(now) {
		t.Fatalf("expected refreshed last_used_at=%v, got %v", now, lastUsed)
	}

	// 3. Revoked, expired, and archived-workspace integration_tokens fail with ErrInvalidToken.
	if _, err := svc.AuthenticateBearer(ctx, rawRevoked); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("revoked integration_token: got %v, want ErrInvalidToken", err)
	}
	if _, err := svc.AuthenticateBearer(ctx, rawExpired); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expired integration_token: got %v, want ErrInvalidToken", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE magatzem.workspaces SET status = 'archived' WHERE id = $1`, wsID); err != nil {
		t.Fatalf("archive workspace: %v", err)
	}
	if _, err := svc.AuthenticateBearer(ctx, rawActive); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("archived workspace integration_token: got %v, want ErrInvalidToken", err)
	}

	// 4. Disabled user invalidates even an unexpired JWT immediately.
	if _, err := pool.Exec(ctx, `UPDATE magatzem.users SET status = 'disabled' WHERE id = $1`, userID); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if _, err := svc.AuthenticateBearer(ctx, jwtTok); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("disabled user JWT: got %v, want ErrInvalidToken", err)
	}
}
