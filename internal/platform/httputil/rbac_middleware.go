package httputil

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const (
	workspaceIDHeader        = "X-Workspace-Id"
	workspaceIDCtxKey ctxKey = "workspace_id"
	workspaceCtxKey   ctxKey = "workspace_context"
)

// WorkspaceAuthorizer verifies live workspace membership permissions or integration token scopes.
type WorkspaceAuthorizer interface {
	Authorize(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

// WithWorkspaceContext attaches workspaceID and wsCtx to ctx.
func WithWorkspaceContext(ctx context.Context, workspaceID uuid.UUID, wsCtx wsdomain.WorkspaceContext) context.Context {
	ctx = context.WithValue(ctx, workspaceIDCtxKey, workspaceID)
	return context.WithValue(ctx, workspaceCtxKey, wsCtx)
}

// WorkspaceIDFromContext retrieves the validated workspace UUIDv7 from ctx.
func WorkspaceIDFromContext(ctx context.Context) (uuid.UUID, bool) {
	if ctx == nil {
		return uuid.Nil, false
	}
	id, ok := ctx.Value(workspaceIDCtxKey).(uuid.UUID)
	return id, ok && id != uuid.Nil
}

// WorkspaceContextFromContext retrieves the authorized WorkspaceContext from ctx.
func WorkspaceContextFromContext(ctx context.Context) (wsdomain.WorkspaceContext, bool) {
	if ctx == nil {
		return wsdomain.WorkspaceContext{}, false
	}
	c, ok := ctx.Value(workspaceCtxKey).(wsdomain.WorkspaceContext)
	return c, ok
}

// WorkspaceRBAC enforces X-Workspace-Id UUIDv7 and live RBAC permission/scope authorization.
func WorkspaceRBAC(authorizer WorkspaceAuthorizer, req wsdomain.AccessRequirement, logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if authorizer == nil {
				if logger != nil {
					logger.Error("workspace rbac middleware misconfigured: nil authorizer",
						slog.String("request_id", RequestIDFromContext(r.Context())),
					)
				}
				WriteError(w, r, http.StatusInternalServerError, CodeInternalError, "Authorization service is unavailable.", nil)
				return
			}
			principal, ok := PrincipalFromContext(r.Context())
			if !ok {
				writeUnauthorized(w, r, "Authentication is required.")
				return
			}

			rawWSHeader, present, duplicate := SingleHeader(r, workspaceIDHeader)
			if duplicate {
				WriteError(w, r, http.StatusBadRequest, CodeValidationError, "X-Workspace-Id header must not be duplicated.", map[string]any{"field": workspaceIDHeader})
				return
			}
			rawWS := strings.TrimSpace(rawWSHeader)
			if !present || rawWS == "" {
				WriteError(w, r, http.StatusBadRequest, CodeValidationError, "X-Workspace-Id header is required.", nil)
				return
			}
			wsID, err := uuid.Parse(rawWS)
			if err != nil || !wsdomain.IsValidUUIDv7(wsID) {
				WriteError(w, r, http.StatusBadRequest, CodeValidationError, "X-Workspace-Id must be a valid UUIDv7.", nil)
				return
			}

			wsCtx, err := authorizer.Authorize(r.Context(), principal, wsID, req)
			if err != nil {
				switch {
				case errors.Is(err, wsdomain.ErrForbidden):
					WriteError(w, r, http.StatusForbidden, CodeForbiddenPermission, "Insufficient permissions for workspace.", nil)
				case errors.Is(err, wsdomain.ErrValidation):
					msg := strings.TrimPrefix(err.Error(), wsdomain.ErrValidation.Error()+": ")
					WriteError(w, r, http.StatusBadRequest, CodeValidationError, msg, nil)
				default:
					if logger != nil {
						logger.Error("workspace rbac authorization failed",
							slog.String("error", err.Error()),
							slog.String("workspace_id", wsID.String()),
							slog.String("request_id", RequestIDFromContext(r.Context())),
						)
					}
					WriteError(w, r, http.StatusInternalServerError, CodeInternalError, "Internal server error.", nil)
				}
				return
			}

			next.ServeHTTP(w, r.WithContext(WithWorkspaceContext(r.Context(), wsID, wsCtx)))
		})
	}
}
