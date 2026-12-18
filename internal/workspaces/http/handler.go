package wshttp

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/internal/workspaces/application"
	"github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// Handler exposes HTTP endpoints for workspace context, RBAC members, and integration tokens.
type Handler struct {
	service    *application.Service
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewHandler constructs a workspaces HTTP handler.
func NewHandler(
	service *application.Service,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *Handler {
	return &Handler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts workspace RBAC endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	protect := func(req domain.AccessRequirement, fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, req, h.logger))
	}

	mux.Handle("GET /v1/workspaces/current", protect(domain.AccessRequirement{}, h.getCurrentWorkspace))
	mux.Handle("GET /v1/workspace/members", protect(domain.AccessRequirement{OwnerOnly: true}, h.listMembers))
	mux.Handle("PUT /v1/workspace/members/{userId}/permissions", protect(domain.AccessRequirement{OwnerOnly: true}, h.updateMemberPermissions))
	mux.Handle("GET /v1/integration-tokens", protect(domain.AccessRequirement{OwnerOnly: true}, h.listIntegrationTokens))
	mux.Handle("POST /v1/integration-tokens", protect(domain.AccessRequirement{OwnerOnly: true}, h.createIntegrationToken))
	mux.Handle("DELETE /v1/integration-tokens/{tokenId}", protect(domain.AccessRequirement{OwnerOnly: true}, h.revokeIntegrationToken))
}

func setNoStoreHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func (h *Handler) getCurrentWorkspace(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	wsCtx, ok := httputil.WorkspaceContextFromContext(r.Context())
	if !ok {
		if h.logger != nil {
			h.logger.Error("workspaces handler missing workspace context",
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Workspace context unavailable.", nil)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, wsCtx)
}

func (h *Handler) listMembers(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := h.extractCaller(w, r)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	members, err := h.service.ListMembers(r.Context(), principal, wsID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"items": members})
}

type updatePermissionsRequest struct {
	InventoryRead   string `json:"inventoryRead"`
	InventoryUse    string `json:"inventoryUse"`
	InventoryManage string `json:"inventoryManage"`
	AnalyticsRead   string `json:"analyticsRead"`
	ExpectedVersion *int   `json:"expectedVersion"`
}

func (h *Handler) updateMemberPermissions(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := h.extractCaller(w, r)
	if !ok {
		return
	}
	targetUserID, err := parseUUIDv7Path(r.PathValue("userId"), "userId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	var req updatePermissionsRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	updated, err := h.service.UpdateMemberPermissions(r.Context(), principal, wsID, targetUserID, domain.Permissions{
		InventoryRead:   req.InventoryRead,
		InventoryUse:    req.InventoryUse,
		InventoryManage: req.InventoryManage,
		AnalyticsRead:   req.AnalyticsRead,
	}, req.ExpectedVersion)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}

func (h *Handler) listIntegrationTokens(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := h.extractCaller(w, r)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	tokens, err := h.service.ListIntegrationTokens(r.Context(), principal, wsID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"items": tokens})
}

type createIntegrationTokenRequest struct {
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

func (h *Handler) createIntegrationToken(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)

	principal, wsID, ok := h.extractCaller(w, r)
	if !ok {
		return
	}

	var req createIntegrationTokenRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	created, err := h.service.CreateIntegrationToken(r.Context(), principal, wsID, req.Name, req.Scopes, req.ExpiresAt)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

func (h *Handler) revokeIntegrationToken(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := h.extractCaller(w, r)
	if !ok {
		return
	}
	tokenID, err := parseUUIDv7Path(r.PathValue("tokenId"), "tokenId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	if err := h.service.RevokeIntegrationToken(r.Context(), principal, wsID, tokenID); err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) extractCaller(w http.ResponseWriter, r *http.Request) (authdomain.Principal, uuid.UUID, bool) {
	principal, ok := httputil.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httputil.WriteError(w, r, http.StatusUnauthorized, httputil.CodeUnauthorized, "Authentication is required.", nil)
		return authdomain.Principal{}, uuid.Nil, false
	}
	wsID, ok := httputil.WorkspaceIDFromContext(r.Context())
	if !ok {
		if h.logger != nil {
			h.logger.Error("workspaces handler missing workspace id in context",
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Workspace context unavailable.", nil)
		return authdomain.Principal{}, uuid.Nil, false
	}
	return principal, wsID, true
}

func parseUUIDv7Path(raw, field string) (uuid.UUID, error) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil || !domain.IsValidUUIDv7(id) {
		return uuid.Nil, &httputil.APIError{
			Status:  http.StatusBadRequest,
			Code:    httputil.CodeValidationError,
			Message: field + " must be a valid UUIDv7.",
		}
	}
	return id, nil
}

func (h *Handler) writeMappedError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *httputil.APIError
	if errors.As(err, &apiErr) {
		httputil.WriteAPIError(w, r, apiErr)
		return
	}
	switch {
	case errors.Is(err, domain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrForbidden):
		httputil.WriteError(w, r, http.StatusForbidden, httputil.CodeForbiddenPermission, "Insufficient permissions for workspace.", nil)
	case errors.Is(err, domain.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "Resource not found.", nil)
	case errors.Is(err, domain.ErrVersionConflict):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeVersionConflict, "Resource version conflict.", nil)
	default:
		if h.logger != nil {
			h.logger.Error("workspaces handler failed",
				slog.String("error", err.Error()),
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Internal server error.", nil)
	}
}
