package httputil_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
)

type stubAuthenticator struct {
	fn func(ctx context.Context, rawToken string) (authdomain.Principal, error)
}

func (s stubAuthenticator) AuthenticateBearer(ctx context.Context, rawToken string) (authdomain.Principal, error) {
	return s.fn(ctx, rawToken)
}

func TestAuthMiddlewareRejectsMissingAndInvalidTokens(t *testing.T) {
	auth := stubAuthenticator{
		fn: func(_ context.Context, rawToken string) (authdomain.Principal, error) {
			if rawToken == "boom" {
				return authdomain.Principal{}, errors.New("db unavailable")
			}
			return authdomain.Principal{}, authdomain.ErrInvalidToken
		},
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	h := httputil.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
		httputil.RequestID,
		httputil.Auth(auth, logger),
	)

	cases := []struct {
		name       string
		authHeader string
		wantStatus int
		wantCode   string
	}{
		{name: "missing header", authHeader: "", wantStatus: http.StatusUnauthorized, wantCode: httputil.CodeUnauthorized},
		{name: "basic scheme", authHeader: "Basic abc", wantStatus: http.StatusUnauthorized, wantCode: httputil.CodeUnauthorized},
		{name: "empty bearer", authHeader: "Bearer ", wantStatus: http.StatusUnauthorized, wantCode: httputil.CodeUnauthorized},
		{name: "invalid token", authHeader: "Bearer bad-jwt", wantStatus: http.StatusUnauthorized, wantCode: httputil.CodeUnauthorized},
		{name: "internal error", authHeader: "Bearer boom", wantStatus: http.StatusInternalServerError, wantCode: httputil.CodeInternalError},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/protected", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("expected WWW-Authenticate=Bearer, got %q", rec.Header().Get("WWW-Authenticate"))
			}
			var env httputil.ErrorEnvelope
			if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
				t.Fatalf("decode error: %v", err)
			}
			if env.Error.Code != tc.wantCode || env.Error.RequestID == "" {
				t.Fatalf("unexpected error envelope: %+v", env)
			}
		})
	}

	logged := logBuf.String()
	if !strings.Contains(logged, "bearer authentication failed") || !strings.Contains(logged, "db unavailable") {
		t.Fatalf("expected internal error to be logged with context, got: %s", logged)
	}
	if strings.Contains(logged, "boom") || strings.Contains(logged, "bad-jwt") {
		t.Fatalf("raw bearer token leaked into logs: %s", logged)
	}
}

func TestAuthMiddlewareInjectsPrincipalAndNeverLogsTokens(t *testing.T) {
	userID, _ := uuid.NewV7()
	tokID, _ := uuid.NewV7()
	wsID, _ := uuid.NewV7()

	const rawJWT = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.sig_secret_jwt_xyz"
	const rawIntegration = "mgz_it_secret_integration_token_xyz"

	auth := stubAuthenticator{
		fn: func(_ context.Context, rawToken string) (authdomain.Principal, error) {
			switch rawToken {
			case rawJWT:
				return authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: userID}, nil
			case rawIntegration:
				return authdomain.Principal{
					Kind:               authdomain.PrincipalIntegrationToken,
					IntegrationTokenID: tokID,
					WorkspaceID:        wsID,
					Scopes:             []string{"rfid:ingest"},
				}, nil
			default:
				return authdomain.Principal{}, authdomain.ErrInvalidToken
			}
		},
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	h := httputil.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := httputil.PrincipalFromContext(r.Context())
			if !ok {
				t.Fatal("expected principal in context")
			}
			httputil.WriteJSON(w, http.StatusOK, map[string]any{"kind": string(p.Kind)})
		}),
		httputil.RequestID,
		httputil.StructuredLogger(logger),
		httputil.Auth(auth, logger),
	)

	// 1. User JWT.
	req1 := httptest.NewRequest(http.MethodGet, "/v1/protected", nil)
	req1.Header.Set("Authorization", "bearer "+rawJWT)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), `"user"`) {
		t.Fatalf("user request failed: code=%d body=%s", rec1.Code, rec1.Body.String())
	}

	// 2. Integration token.
	req2 := httptest.NewRequest(http.MethodGet, "/v1/protected", nil)
	req2.Header.Set("Authorization", "Bearer "+rawIntegration)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"integration_token"`) {
		t.Fatalf("integration request failed: code=%d body=%s", rec2.Code, rec2.Body.String())
	}

	logged := logBuf.String()
	if strings.Contains(logged, rawJWT) || strings.Contains(logged, rawIntegration) {
		t.Fatalf("raw token leaked in structured logs: %s", logged)
	}
}

func TestAuthMiddlewareNilAuthenticatorReturns500(t *testing.T) {
	h := httputil.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
		httputil.RequestID,
		httputil.Auth(nil, nil),
	)

	req := httptest.NewRequest(http.MethodGet, "/v1/protected", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	var env httputil.ErrorEnvelope
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if env.Error.Code != httputil.CodeInternalError {
		t.Fatalf("code = %q, want INTERNAL_ERROR", env.Error.Code)
	}
}

func TestAuthMiddlewareRejectsDuplicateAuthorizationHeader(t *testing.T) {
	called := false
	auth := stubAuthenticator{
		fn: func(_ context.Context, _ string) (authdomain.Principal, error) {
			called = true
			return authdomain.Principal{}, nil
		},
	}
	h := httputil.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
		httputil.RequestID,
		httputil.Auth(auth, nil),
	)

	req := httptest.NewRequest(http.MethodGet, "/v1/protected", nil)
	req.Header.Add("Authorization", "Bearer tok1")
	req.Header.Add("Authorization", "Bearer tok2")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized || called {
		t.Fatalf("duplicate Authorization got status=%d called=%v, want 401/false", rec.Code, called)
	}
}
