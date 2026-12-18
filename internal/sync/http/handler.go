package synchttp

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	syncapp "github.com/odiseo0/magatzem-api/internal/sync/application"
	"github.com/odiseo0/magatzem-api/internal/sync/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// Handler exposes HTTP endpoints for offline-first sync snapshots, incremental changes, and operation batches.
type Handler struct {
	readSvc    *syncapp.ReadService
	opsSvc     *syncapp.OperationsService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewHandler constructs a sync Handler.
func NewHandler(
	readSvc *syncapp.ReadService,
	opsSvc *syncapp.OperationsService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *Handler {
	return &Handler{
		readSvc:    readSvc,
		opsSvc:     opsSvc,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts sync endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	protect := func(req wsdomain.AccessRequirement, fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, req, h.logger))
	}

	readReq := wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryRead,
		IntegrationScope: wsdomain.ScopeInventoryRead,
	}

	mux.Handle("GET /v1/sync/snapshot", protect(readReq, h.snapshot))
	mux.Handle("GET /v1/sync/changes", protect(readReq, h.changes))
	mux.Handle("POST /v1/sync/operations", protect(syncapp.SyncBatchAccessRequirement, h.operations))
}

func (h *Handler) snapshot(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	snap, err := h.readSvc.Snapshot(r.Context(), principal, wsID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, snap)
}

func (h *Handler) changes(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	q := r.URL.Query()
	var cursor int64
	if rawCursor := strings.TrimSpace(q.Get("cursor")); rawCursor != "" {
		parsed, err := strconv.ParseInt(rawCursor, 10, 64)
		if err != nil || parsed < 0 {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "cursor must be a non-negative integer.", map[string]any{"field": "cursor"})
			return
		}
		cursor = parsed
	}

	limit := domain.DefaultChangesLimit
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 || parsed > domain.MaxChangesLimit {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "limit must be an integer between 1 and 500.", map[string]any{"field": "limit"})
			return
		}
		limit = parsed
	}

	res, err := h.readSvc.Changes(r.Context(), principal, wsID, syncapp.ListChangesInput{
		Cursor:   cursor,
		Limit:    limit,
		Audience: q.Get("audience"),
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

type processOperationsRequest struct {
	DeviceID   string                     `json:"deviceId"`
	Operations []domain.OperationEnvelope `json:"operations"`
}

func (h *Handler) operations(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	var req processOperationsRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	res, err := h.opsSvc.Process(r.Context(), principal, wsID, syncapp.ProcessOperationsInput{
		DeviceID:   req.DeviceID,
		Operations: req.Operations,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) writeMappedError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *httputil.APIError
	if errors.As(err, &apiErr) {
		httputil.WriteAPIError(w, r, apiErr)
		return
	}

	switch {
	case errors.Is(err, wsdomain.ErrForbidden) || errors.Is(err, domain.ErrForbidden):
		httputil.WriteError(w, r, http.StatusForbidden, httputil.CodeForbiddenPermission, "Insufficient permissions for workspace.", nil)
	case errors.Is(err, domain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, invdomain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), invdomain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, wsdomain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), wsdomain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	default:
		if h.logger != nil {
			h.logger.Error("sync handler unexpected error",
				slog.String("error", err.Error()),
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Internal server error.", nil)
	}
}

func setNoStoreHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func extractCaller(w http.ResponseWriter, r *http.Request, logger *slog.Logger) (authdomain.Principal, uuid.UUID, bool) {
	principal, ok := httputil.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httputil.WriteError(w, r, http.StatusUnauthorized, httputil.CodeUnauthorized, "Authentication is required.", nil)
		return authdomain.Principal{}, uuid.Nil, false
	}
	wsID, ok := httputil.WorkspaceIDFromContext(r.Context())
	if !ok {
		if logger != nil {
			logger.Error("sync handler missing workspace id in context",
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Workspace context unavailable.", nil)
		return authdomain.Principal{}, uuid.Nil, false
	}
	return principal, wsID, true
}
