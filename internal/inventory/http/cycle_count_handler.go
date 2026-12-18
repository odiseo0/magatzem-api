package invhttp

import (
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// CycleCountHandler exposes HTTP endpoints for cycle counts (/v1/cycle-counts*).
type CycleCountHandler struct {
	service    *application.CycleCountService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewCycleCountHandler constructs a CycleCountHandler.
func NewCycleCountHandler(
	service *application.CycleCountService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *CycleCountHandler {
	return &CycleCountHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts cycle count endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *CycleCountHandler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	protect := func(req wsdomain.AccessRequirement, fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, req, h.logger))
	}

	// Human-only permission (no IntegrationScope): started_by_user_id is NOT NULL.
	humanUseReq := wsdomain.AccessRequirement{
		HumanPermission: wsdomain.PermInventoryUse,
	}

	mux.Handle("POST /v1/cycle-counts", protect(humanUseReq, h.start))
	mux.Handle("POST /v1/cycle-counts/{cycleCountId}/submit", protect(humanUseReq, h.submit))
}

type startCycleCountRequest struct {
	ID         *uuid.UUID       `json:"id"`
	LocationID *uuid.UUID       `json:"locationId"`
	ABCScope   *domain.ABCScope `json:"abcScope"`
}

func (h *CycleCountHandler) start(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Cycle count service is unavailable.", nil)
		return
	}

	var req startCycleCountRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	created, err := h.service.Start(r.Context(), principal, wsID, application.StartCycleCountInput{
		ID:         req.ID,
		LocationID: req.LocationID,
		ABCScope:   req.ABCScope,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

type cycleCountLineRequest struct {
	ID            *uuid.UUID           `json:"id"`
	ItemID        uuid.UUID            `json:"itemId"`
	LocationID    *uuid.UUID           `json:"locationId"`
	CountedQty    *int                 `json:"countedQty"`
	CaptureMethod domain.CaptureMethod `json:"captureMethod"`
}

type submitCycleCountRequest struct {
	Lines       []cycleCountLineRequest `json:"lines"`
	Reason      *string                 `json:"reason"`
	OperationID *uuid.UUID              `json:"operationId"`
}

func (h *CycleCountHandler) submit(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Cycle count service is unavailable.", nil)
		return
	}
	ccID, err := parseUUIDv7Path(r.PathValue("cycleCountId"), "cycleCountId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req submitCycleCountRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	lines := make([]application.CycleCountLineInput, 0, len(req.Lines))
	for i, l := range req.Lines {
		if l.CountedQty == nil {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "countedQty is required on every cycle count line.", map[string]any{"field": "lines.countedQty", "index": i})
			return
		}
		lines = append(lines, application.CycleCountLineInput{
			ID:            l.ID,
			ItemID:        l.ItemID,
			LocationID:    l.LocationID,
			CountedQty:    *l.CountedQty,
			CaptureMethod: l.CaptureMethod,
		})
	}

	opID, ok := resolveOperationID(w, r, req.OperationID)
	if !ok {
		return
	}

	res, err := h.service.Submit(r.Context(), principal, wsID, ccID, application.SubmitCycleCountInput{
		Lines:       lines,
		Reason:      req.Reason,
		OperationID: opID,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if res.IdempotentReplay {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}
