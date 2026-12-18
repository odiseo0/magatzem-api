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

// LocationHandler exposes HTTP endpoints for warehouse locations.
type LocationHandler struct {
	service    *application.LocationService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewLocationHandler constructs a LocationHandler.
func NewLocationHandler(
	service *application.LocationService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *LocationHandler {
	return &LocationHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts location endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *LocationHandler) RegisterRoutes(mux *http.ServeMux) {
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
	manageReq := wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryManage,
		IntegrationScope: wsdomain.ScopeInventoryManage,
	}

	mux.Handle("GET /v1/locations", protect(readReq, h.listLocations))
	mux.Handle("GET /v1/locations/lookup", protect(readReq, h.lookupLocation))
	mux.Handle("POST /v1/locations", protect(manageReq, h.createLocation))
	mux.Handle("PATCH /v1/locations/{locationId}", protect(manageReq, h.updateLocation))
}

func (h *LocationHandler) listLocations(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	q, ok := httputil.ParseStrictQuery(w, r, "parentId", "locationType", "locationRole", "status", "view", "page", "limit")
	if !ok {
		return
	}
	page, limit, err := parsePaginationQuery(q)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	in := application.ListLocationsInput{
		Page:  page,
		Limit: limit,
	}

	if rawParent := strings.TrimSpace(q.Get("parentId")); rawParent != "" {
		if strings.EqualFold(rawParent, "root") {
			in.RootOnly = true
		} else {
			pid, err := parseUUIDv7Path(rawParent, "parentId")
			if err != nil {
				writeMappedError(w, r, h.logger, err)
				return
			}
			in.ParentID = &pid
		}
	}
	if rawType := strings.TrimSpace(q.Get("locationType")); rawType != "" {
		lt := domain.LocationType(rawType)
		if !lt.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid locationType filter.", map[string]any{"field": "locationType"})
			return
		}
		in.LocationType = &lt
	}
	if rawRole := strings.TrimSpace(q.Get("locationRole")); rawRole != "" {
		lr := domain.LocationRole(rawRole)
		if !lr.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid locationRole filter.", map[string]any{"field": "locationRole"})
			return
		}
		in.LocationRole = &lr
	}
	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.RecordStatus(rawStatus)
		if !st.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid status filter.", map[string]any{"field": "status"})
			return
		}
		in.Status = &st
	}
	if rawView := strings.TrimSpace(q.Get("view")); rawView != "" {
		switch rawView {
		case "tree":
			in.TreeView = true
		case "list":
			in.TreeView = false
		default:
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "view must be 'list' or 'tree'.", map[string]any{"field": "view"})
			return
		}
	}

	res, err := h.service.List(r.Context(), principal, wsID, in)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if in.TreeView {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"items": res.Tree,
			"total": res.Total,
		})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"items": res.Items,
		"total": res.Total,
		"page":  res.Page,
		"limit": res.Limit,
	})
}

func (h *LocationHandler) lookupLocation(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	q, ok := httputil.ParseStrictQuery(w, r, "qrToken", "rfidEpc")
	if !ok {
		return
	}
	loc, err := h.service.Lookup(r.Context(), principal, wsID, q.Get("qrToken"), q.Get("rfidEpc"))
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, loc)
}

type createLocationRequest struct {
	ID           *uuid.UUID           `json:"id"`
	ParentID     *uuid.UUID           `json:"parentId"`
	Name         string               `json:"name"`
	Code         string               `json:"code"`
	LocationType domain.LocationType  `json:"locationType"`
	LocationRole *domain.LocationRole `json:"locationRole"`
	QRToken      *string              `json:"qrToken"`
	RFIDEPC      *string              `json:"rfidEpc"`
	MapX         *string              `json:"mapX"`
	MapY         *string              `json:"mapY"`
	Status       *domain.RecordStatus `json:"status"`
}

func (h *LocationHandler) createLocation(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	var req createLocationRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	created, err := h.service.Create(r.Context(), principal, wsID, application.CreateLocationInput{
		ID:           req.ID,
		ParentID:     req.ParentID,
		Name:         req.Name,
		Code:         req.Code,
		LocationType: req.LocationType,
		LocationRole: req.LocationRole,
		QRToken:      req.QRToken,
		RFIDEPC:      req.RFIDEPC,
		MapX:         req.MapX,
		MapY:         req.MapY,
		Status:       req.Status,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

type updateLocationRequest struct {
	ExpectedVersion *int                              `json:"expectedVersion"`
	ParentID        jsonOptional[uuid.UUID]           `json:"parentId"`
	Name            jsonOptional[string]              `json:"name"`
	Code            jsonOptional[string]              `json:"code"`
	LocationType    jsonOptional[domain.LocationType] `json:"locationType"`
	LocationRole    jsonOptional[domain.LocationRole] `json:"locationRole"`
	QRToken         jsonOptional[string]              `json:"qrToken"`
	RFIDEPC         jsonOptional[string]              `json:"rfidEpc"`
	MapX            jsonOptional[string]              `json:"mapX"`
	MapY            jsonOptional[string]              `json:"mapY"`
	Status          jsonOptional[domain.RecordStatus] `json:"status"`
}

func (h *LocationHandler) updateLocation(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	locID, err := parseUUIDv7Path(r.PathValue("locationId"), "locationId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req updateLocationRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "expectedVersion is required and must be >= 1.", map[string]any{"field": "expectedVersion"})
		return
	}

	updated, err := h.service.Update(r.Context(), principal, wsID, locID, application.UpdateLocationInput{
		ExpectedVersion: *req.ExpectedVersion,
		ParentID:        req.ParentID.toDomain(),
		Name:            req.Name.toDomain(),
		Code:            req.Code.toDomain(),
		LocationType:    req.LocationType.toDomain(),
		LocationRole:    req.LocationRole.toDomain(),
		QRToken:         req.QRToken.toDomain(),
		RFIDEPC:         req.RFIDEPC.toDomain(),
		MapX:            req.MapX.toDomain(),
		MapY:            req.MapY.toDomain(),
		Status:          req.Status.toDomain(),
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}
