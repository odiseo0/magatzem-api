package invhttp

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// IncidentHandler exposes rapid floor/dock incident endpoints (/v1/incidents*).
type IncidentHandler struct {
	service    *application.IncidentService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewIncidentHandler constructs an IncidentHandler.
func NewIncidentHandler(
	service *application.IncidentService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *IncidentHandler {
	return &IncidentHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts incident endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *IncidentHandler) RegisterRoutes(mux *http.ServeMux) {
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
	useReq := wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryUse,
		IntegrationScope: wsdomain.ScopeInventoryUse,
	}
	manageReq := wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryManage,
		IntegrationScope: wsdomain.ScopeInventoryManage,
	}

	mux.Handle("POST /v1/incidents", protect(useReq, h.create))
	mux.Handle("GET /v1/incidents", protect(readReq, h.list))
	mux.Handle("PATCH /v1/incidents/{incidentId}/resolve", protect(manageReq, h.resolve))
}

type createIncidentRequest struct {
	ID             *uuid.UUID          `json:"id"`
	IncidentType   domain.IncidentType `json:"incidentType"`
	ItemID         *uuid.UUID          `json:"itemId"`
	LocationID     *uuid.UUID          `json:"locationId"`
	RestockOrderID *uuid.UUID          `json:"restockOrderId"`
	BatchID        *uuid.UUID          `json:"batchId"`
	ScanSessionID  *uuid.UUID          `json:"scanSessionId"`
	UnknownEPC     *string             `json:"unknownEpc"`
	PhotoMediaID   *uuid.UUID          `json:"photoMediaId"`
	Notes          *string             `json:"notes"`
}

func (h *IncidentHandler) create(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Incident service is unavailable.", nil)
		return
	}

	var req createIncidentRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	created, err := h.service.Create(r.Context(), principal, wsID, application.CreateIncidentInput{
		ID:             req.ID,
		IncidentType:   req.IncidentType,
		ItemID:         req.ItemID,
		LocationID:     req.LocationID,
		RestockOrderID: req.RestockOrderID,
		BatchID:        req.BatchID,
		ScanSessionID:  req.ScanSessionID,
		UnknownEPC:     req.UnknownEPC,
		PhotoMediaID:   req.PhotoMediaID,
		Notes:          req.Notes,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

func (h *IncidentHandler) list(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Incident service is unavailable.", nil)
		return
	}
	q, ok := httputil.ParseStrictQuery(w, r, "status", "incidentType", "page", "limit")
	if !ok {
		return
	}
	page, limit, err := parsePaginationQuery(q)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	in := application.ListIncidentsInput{Page: page, Limit: limit}
	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.IncidentStatus(rawStatus)
		if !st.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid status filter.", map[string]any{"field": "status"})
			return
		}
		in.Status = &st
	}
	if rawType := strings.TrimSpace(q.Get("incidentType")); rawType != "" {
		it := domain.IncidentType(rawType)
		if !it.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid incidentType filter.", map[string]any{"field": "incidentType"})
			return
		}
		in.IncidentType = &it
	}

	res, err := h.service.List(r.Context(), principal, wsID, in)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

type resolveIncidentRequest struct {
	Status domain.IncidentStatus `json:"status"`
	Notes  *string               `json:"notes"`
}

func (h *IncidentHandler) resolve(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Incident service is unavailable.", nil)
		return
	}
	incidentID, err := parseUUIDv7Path(r.PathValue("incidentId"), "incidentId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req resolveIncidentRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	resolved, err := h.service.Resolve(r.Context(), principal, wsID, incidentID, application.ResolveIncidentInput{
		Status: req.Status,
		Notes:  req.Notes,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, resolved)
}
