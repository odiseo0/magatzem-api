package httputil

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
)

const principalCtxKey ctxKey = "auth_principal"

// TokenAuthenticator verifies a raw bearer token and resolves the caller Principal.
type TokenAuthenticator interface {
	AuthenticateBearer(ctx context.Context, rawToken string) (authdomain.Principal, error)
}

// WithPrincipal attaches p to ctx.
func WithPrincipal(ctx context.Context, p authdomain.Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey, p)
}

// PrincipalFromContext retrieves the authenticated Principal bound to ctx.
func PrincipalFromContext(ctx context.Context) (authdomain.Principal, bool) {
	if ctx == nil {
		return authdomain.Principal{}, false
	}
	p, ok := ctx.Value(principalCtxKey).(authdomain.Principal)
	return p, ok
}

// Auth enforces Bearer token authentication (JWT or integration_token) without logging raw credentials.
func Auth(authenticator TokenAuthenticator, logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if authenticator == nil {
				if logger != nil {
					logger.Error("auth middleware misconfigured: nil authenticator",
						slog.String("request_id", RequestIDFromContext(r.Context())),
					)
				}
				WriteError(w, r, http.StatusInternalServerError, CodeInternalError, "Authentication service is unavailable.", nil)
				return
			}
			authHeader, present, duplicate := SingleHeader(r, "Authorization")
			if duplicate || !present {
				writeUnauthorized(w, r, "Missing or invalid bearer token.")
				return
			}
			rawToken, ok := parseBearerHeader(authHeader)
			if !ok {
				writeUnauthorized(w, r, "Missing or invalid bearer token.")
				return
			}

			principal, err := authenticator.AuthenticateBearer(r.Context(), rawToken)
			if err != nil {
				if errors.Is(err, authdomain.ErrInvalidToken) {
					writeUnauthorized(w, r, "Invalid or expired bearer token.")
					return
				}
				if logger != nil {
					logger.Error("bearer authentication failed",
						slog.String("error", err.Error()),
						slog.String("request_id", RequestIDFromContext(r.Context())),
					)
				}
				WriteError(w, r, http.StatusInternalServerError, CodeInternalError, "Internal server error.", nil)
				return
			}

			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
		})
	}
}

func parseBearerHeader(header string) (string, bool) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

func writeUnauthorized(w http.ResponseWriter, r *http.Request, msg string) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	WriteError(w, r, http.StatusUnauthorized, CodeUnauthorized, msg, nil)
}
