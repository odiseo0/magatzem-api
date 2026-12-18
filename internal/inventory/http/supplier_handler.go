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

// SupplierHandler exposes HTTP endpoints for workspace suppliers.
type SupplierHandler struct {
	service    *application.SupplierService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewSupplierHandler constructs a SupplierHandler.
func NewSupplierHandler(
	service *application.SupplierService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *SupplierHandler {
	return &SupplierHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts supplier endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *SupplierHandler) RegisterRoutes(mux *http.ServeMux) {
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

	mux.Handle("GET /v1/suppliers", protect(readReq, h.listSuppliers))
	mux.Handle("POST /v1/suppliers", protect(manageReq, h.createSupplier))
	mux.Handle("PATCH /v1/suppliers/{supplierId}", protect(manageReq, h.updateSupplier))
}

func (h *SupplierHandler) listSuppliers(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	q, ok := httputil.ParseStrictQuery(w, r, "q", "status", "page", "limit")
	if !ok {
		return
	}
	page, limit, err := parsePaginationQuery(q)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	in := application.ListSuppliersInput{
		Query: q.Get("q"),
		Page:  page,
		Limit: limit,
	}
	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.RecordStatus(rawStatus)
		if !st.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid status filter.", map[string]any{"field": "status"})
			return
		}
		in.Status = &st
	}

	res, err := h.service.List(r.Context(), principal, wsID, in)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"items": res.Items,
		"total": res.Total,
		"page":  res.Page,
		"limit": res.Limit,
	})
}

type createSupplierRequest struct {
	ID              *uuid.UUID           `json:"id"`
	Name            string               `json:"name"`
	PhoneCode       *string              `json:"phoneCode"`
	Phone           *string              `json:"phone"`
	Email           *string              `json:"email"`
	AvgLeadTimeDays *int                 `json:"avgLeadTimeDays"`
	Notes           *string              `json:"notes"`
	Status          *domain.RecordStatus `json:"status"`
}

func (h *SupplierHandler) createSupplier(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	var req createSupplierRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	created, err := h.service.Create(r.Context(), principal, wsID, application.CreateSupplierInput{
		ID:              req.ID,
		Name:            req.Name,
		PhoneCode:       req.PhoneCode,
		Phone:           req.Phone,
		Email:           req.Email,
		AvgLeadTimeDays: req.AvgLeadTimeDays,
		Notes:           req.Notes,
		Status:          req.Status,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

type updateSupplierRequest struct {
	ExpectedVersion *int                              `json:"expectedVersion"`
	Name            jsonOptional[string]              `json:"name"`
	PhoneCode       jsonOptional[string]              `json:"phoneCode"`
	Phone           jsonOptional[string]              `json:"phone"`
	Email           jsonOptional[string]              `json:"email"`
	AvgLeadTimeDays jsonOptional[int]                 `json:"avgLeadTimeDays"`
	Notes           jsonOptional[string]              `json:"notes"`
	Status          jsonOptional[domain.RecordStatus] `json:"status"`
}

func (h *SupplierHandler) updateSupplier(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	supID, err := parseUUIDv7Path(r.PathValue("supplierId"), "supplierId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req updateSupplierRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "expectedVersion is required and must be >= 1.", map[string]any{"field": "expectedVersion"})
		return
	}

	updated, err := h.service.Update(r.Context(), principal, wsID, supID, application.UpdateSupplierInput{
		ExpectedVersion: *req.ExpectedVersion,
		Name:            req.Name.toDomain(),
		PhoneCode:       req.PhoneCode.toDomain(),
		Phone:           req.Phone.toDomain(),
		Email:           req.Email.toDomain(),
		AvgLeadTimeDays: req.AvgLeadTimeDays.toDomain(),
		Notes:           req.Notes.toDomain(),
		Status:          req.Status.toDomain(),
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}
