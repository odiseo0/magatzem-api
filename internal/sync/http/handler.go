package synchttp

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	syncapp "github.com/odiseo0/magatzem-api/internal/sync/application"
	"github.com/odiseo0/magatzem-api/internal/sync/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const (
	defaultStreamPollInterval      = 1 * time.Second
	defaultStreamKeepaliveInterval = 15 * time.Second
)

// Handler exposes HTTP endpoints for offline-first sync snapshots, incremental changes,
// operation batches, real-time SSE notifications, and conflict resolution.
type Handler struct {
	readSvc                 *syncapp.ReadService
	opsSvc                  *syncapp.OperationsService
	conflictSvc             *syncapp.ConflictService
	authMw                  func(http.Handler) http.Handler
	authorizer              httputil.WorkspaceAuthorizer
	logger                  *slog.Logger
	streamPollInterval      time.Duration
	streamKeepaliveInterval time.Duration
	shutdownCh              <-chan struct{}
	now                     func() time.Time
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
		readSvc:                 readSvc,
		opsSvc:                  opsSvc,
		authMw:                  authMw,
		authorizer:              authorizer,
		logger:                  logger,
		streamPollInterval:      defaultStreamPollInterval,
		streamKeepaliveInterval: defaultStreamKeepaliveInterval,
		now:                     func() time.Time { return time.Now().UTC() },
	}
}

// WithConflictService injects ConflictService for POST /v1/sync/conflicts/{operationId}/resolve.
func (h *Handler) WithConflictService(svc *syncapp.ConflictService) *Handler {
	h.conflictSvc = svc
	return h
}

// WithStreamIntervals configures SSE poll and keepalive intervals (intended for deterministic tests).
func (h *Handler) WithStreamIntervals(poll, keepalive time.Duration) *Handler {
	if poll > 0 {
		h.streamPollInterval = poll
	}
	if keepalive > 0 {
		h.streamKeepaliveInterval = keepalive
	}
	return h
}

// WithShutdownSignal registers a signal channel that causes active SSE streams to terminate gracefully on server shutdown.
func (h *Handler) WithShutdownSignal(ch <-chan struct{}) *Handler {
	h.shutdownCh = ch
	return h
}

// WithClock overrides the clock used for mid-stream JWT expiry checks (intended for deterministic tests).
func (h *Handler) WithClock(fn func() time.Time) *Handler {
	if fn != nil {
		h.now = fn
	}
	return h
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
	humanManageReq := wsdomain.AccessRequirement{
		HumanPermission: wsdomain.PermInventoryManage,
	}

	mux.Handle("GET /v1/sync/snapshot", protect(readReq, h.snapshot))
	mux.Handle("GET /v1/sync/changes", protect(readReq, h.changes))
	mux.Handle("POST /v1/sync/operations", protect(syncapp.SyncBatchAccessRequirement, h.operations))
	mux.Handle("GET /v1/sync/stream", protect(readReq, h.stream))
	mux.Handle("POST /v1/sync/conflicts/{operationId}/resolve", protect(humanManageReq, h.resolveConflict))
}

func (h *Handler) snapshot(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.readSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Sync read service is unavailable.", nil)
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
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
	if h.readSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Sync read service is unavailable.", nil)
		return
	}

	q, ok := httputil.ParseStrictQuery(w, r, "cursor", "limit", "audience")
	if !ok {
		return
	}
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
	if h.opsSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Sync operations service is unavailable.", nil)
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

func (h *Handler) currentTime() time.Time {
	if h.now != nil {
		return h.now().UTC()
	}
	return time.Now().UTC()
}

func writeSSE(w http.ResponseWriter, rc *http.ResponseController, msg string) error {
	_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	if _, err := fmt.Fprint(w, msg); err != nil {
		return err
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func (h *Handler) stream(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if principal.TokenExpiresAt != nil && !h.currentTime().Before(*principal.TokenExpiresAt) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httputil.WriteError(w, r, http.StatusUnauthorized, httputil.CodeUnauthorized, "Authentication token expired.", nil)
		return
	}
	if h.readSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Sync read service is unavailable.", nil)
		return
	}

	q, ok := httputil.ParseStrictQuery(w, r, "cursor")
	if !ok {
		return
	}
	var startCursor int64
	hasStartCursor := false
	rawStart := ""
	cursorVals, hasCursorParam := q["cursor"]
	if hasCursorParam {
		rawStart = strings.TrimSpace(cursorVals[0])
		if rawStart == "" {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "cursor must not be blank.", map[string]any{"field": "cursor"})
			return
		}
	}
	lastEventID, lastPresent, lastDuplicate := httputil.SingleHeader(r, "Last-Event-ID")
	if lastDuplicate {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Last-Event-ID header must not be duplicated.", map[string]any{"field": "Last-Event-ID"})
		return
	}
	if lastPresent {
		trimmedLast := strings.TrimSpace(lastEventID)
		if trimmedLast == "" {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Last-Event-ID must not be blank.", map[string]any{"field": "Last-Event-ID"})
			return
		}
		if rawStart == "" {
			rawStart = trimmedLast
		}
	}
	if rawStart != "" {
		field := "cursor"
		if !hasCursorParam {
			field = "Last-Event-ID"
		}
		parsed, err := strconv.ParseInt(rawStart, 10, 64)
		if err != nil || parsed < 0 {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "cursor / Last-Event-ID must be a non-negative integer.", map[string]any{"field": field})
			return
		}
		startCursor = parsed
		hasStartCursor = true
	}

	latest, err := h.readSvc.LatestCursor(r.Context(), principal, wsID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	// Disable per-request write deadline on long-lived SSE streams; writeSSE applies bounded per-write deadlines.
	// Source: https://pkg.go.dev/net/http#ResponseController
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	initialMsg := ": connected\n\n"
	lastSent := latest
	if hasStartCursor && latest > startCursor {
		initialMsg += fmt.Sprintf("id: %d\nevent: sync_changed\ndata: {\"cursor\":%d}\n\n", latest, latest)
	}
	if err := writeSSE(w, rc, initialMsg); err != nil {
		return
	}

	select {
	case <-h.shutdownCh:
		return
	default:
	}

	pollInterval := h.streamPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultStreamPollInterval
	}
	keepaliveInterval := h.streamKeepaliveInterval
	if keepaliveInterval <= 0 {
		keepaliveInterval = defaultStreamKeepaliveInterval
	}

	pollTicker := time.NewTicker(pollInterval)
	defer pollTicker.Stop()
	keepaliveTicker := time.NewTicker(keepaliveInterval)
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.shutdownCh:
			return
		case <-keepaliveTicker.C:
			if principal.TokenExpiresAt != nil && !h.currentTime().Before(*principal.TokenExpiresAt) {
				_ = writeSSE(w, rc, "event: revoked\ndata: {\"reason\":\"token_expired\"}\n\n")
				return
			}
			if err := writeSSE(w, rc, ": keepalive\n\n"); err != nil {
				return
			}
		case <-pollTicker.C:
			if principal.TokenExpiresAt != nil && !h.currentTime().Before(*principal.TokenExpiresAt) {
				_ = writeSSE(w, rc, "event: revoked\ndata: {\"reason\":\"token_expired\"}\n\n")
				return
			}
			cur, err := h.readSvc.LatestCursor(r.Context(), principal, wsID)
			if err != nil {
				if r.Context().Err() != nil {
					return
				}
				if errors.Is(err, wsdomain.ErrForbidden) || errors.Is(err, domain.ErrForbidden) {
					_ = writeSSE(w, rc, "event: revoked\ndata: {\"code\":\"FORBIDDEN_PERMISSION\"}\n\n")
					return
				}
				if h.logger != nil {
					h.logger.Error("sync stream cursor poll failed",
						slog.String("error", err.Error()),
						slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
					)
				}
				return
			}
			if cur > lastSent {
				if err := writeSSE(w, rc, fmt.Sprintf("id: %d\nevent: sync_changed\ndata: {\"cursor\":%d}\n\n", cur, cur)); err != nil {
					return
				}
				lastSent = cur
			}
		}
	}
}

type resolveConflictReq struct {
	Resolution             domain.ResolutionKind `json:"resolution"`
	Note                   *string               `json:"note"`
	ReplacementOperationID *uuid.UUID            `json:"replacementOperationId"`
}

func (h *Handler) resolveConflict(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.conflictSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Sync conflict service is unavailable.", nil)
		return
	}

	rawOpID := strings.TrimSpace(r.PathValue("operationId"))
	opID, err := uuid.Parse(rawOpID)
	if err != nil || !invdomain.IsValidUUIDv7(opID) {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "operationId must be a valid UUIDv7.", map[string]any{"field": "operationId"})
		return
	}

	var req resolveConflictReq
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	res, err := h.conflictSvc.ResolveConflict(r.Context(), principal, wsID, opID, syncapp.ResolveConflictInput{
		Resolution:             req.Resolution,
		Note:                   req.Note,
		ReplacementOperationID: req.ReplacementOperationID,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	if res.IdempotentReplay {
		w.Header().Set("Idempotent-Replayed", "true")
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
	case errors.Is(err, domain.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "Sync operation receipt not found.", nil)
	case errors.Is(err, domain.ErrConflict):
		msg := strings.TrimPrefix(err.Error(), domain.ErrConflict.Error()+": ")
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeVersionConflict, msg, nil)
	case errors.Is(err, domain.ErrUnprocessable):
		msg := strings.TrimPrefix(err.Error(), domain.ErrUnprocessable.Error()+": ")
		httputil.WriteError(w, r, http.StatusUnprocessableEntity, httputil.CodeValidationError, msg, nil)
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
