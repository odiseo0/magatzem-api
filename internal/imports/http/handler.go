package importshttp

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/application"
	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// Handler exposes human-only inventory_manage HTTP endpoints for bulk imports and mapping templates.
type Handler struct {
	service    *application.Service
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewHandler constructs an imports HTTP Handler.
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

// RegisterRoutes mounts all 8 bulk-import routes on Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	manageReq := wsdomain.AccessRequirement{HumanPermission: wsdomain.PermInventoryManage}
	protect := func(fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, manageReq, h.logger))
	}

	mux.Handle("POST /v1/imports", protect(h.createJob))
	mux.Handle("GET /v1/imports/{jobId}", protect(h.getJob))
	mux.Handle("POST /v1/imports/{jobId}/validate", protect(h.validateJob))
	mux.Handle("POST /v1/imports/{jobId}/commit", protect(h.commitJob))
	mux.Handle("GET /v1/imports/{jobId}/error-report", protect(h.getErrorReport))
	mux.Handle("GET /v1/imports/mapping-templates", protect(h.listMappingTemplates))
	mux.Handle("POST /v1/imports/mapping-templates", protect(h.createMappingTemplate))
	mux.Handle("DELETE /v1/imports/mapping-templates/{templateId}", protect(h.deleteMappingTemplate))
}

type createImportRequest struct {
	EntityKind        domain.EntityKind `json:"entityKind"`
	SourceMediaID     uuid.UUID         `json:"sourceMediaId"`
	FileFormat        domain.FileFormat `json:"fileFormat"`
	SheetName         *string           `json:"sheetName"`
	HeaderRow         int               `json:"headerRow"`
	Delimiter         *string           `json:"delimiter"`
	MappingTemplateID *uuid.UUID        `json:"mappingTemplateId"`
	Mapping           map[string]string `json:"mapping"`
}

func (h *Handler) createJob(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	var req createImportRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	job, err := h.service.CreateJob(r.Context(), principal, wsID, application.CreateJobInput{
		EntityKind:        req.EntityKind,
		SourceMediaID:     req.SourceMediaID,
		FileFormat:        req.FileFormat,
		SheetName:         req.SheetName,
		HeaderRow:         req.HeaderRow,
		Delimiter:         req.Delimiter,
		MappingTemplateID: req.MappingTemplateID,
		Mapping:           req.Mapping,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, job)
}

func (h *Handler) getJob(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	jobID, err := parseUUIDv7Path(r.PathValue("jobId"), "jobId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	detail, err := h.service.GetJob(r.Context(), principal, wsID, jobID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, detail)
}

type validateImportRequest struct {
	SheetName     *string               `json:"sheetName"`
	HeaderRow     *int                  `json:"headerRow"`
	Delimiter     *string               `json:"delimiter"`
	ImportMode    *domain.ImportMode    `json:"importMode"`
	CommitPolicy  *domain.CommitPolicy  `json:"commitPolicy"`
	DateFormat    *domain.DateFormat    `json:"dateFormat"`
	DecimalFormat *domain.DecimalFormat `json:"decimalFormat"`
	Mapping       map[string]string     `json:"mapping"`
}

func (h *Handler) validateJob(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	jobID, err := parseUUIDv7Path(r.PathValue("jobId"), "jobId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	var req validateImportRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	detail, err := h.service.ValidateJob(r.Context(), principal, wsID, jobID, application.ValidateJobInput{
		SheetName:     req.SheetName,
		HeaderRow:     req.HeaderRow,
		Delimiter:     req.Delimiter,
		ImportMode:    req.ImportMode,
		CommitPolicy:  req.CommitPolicy,
		DateFormat:    req.DateFormat,
		DecimalFormat: req.DecimalFormat,
		Mapping:       req.Mapping,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) commitJob(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	jobID, err := parseUUIDv7Path(r.PathValue("jobId"), "jobId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	job, err := h.service.CommitJob(r.Context(), principal, wsID, jobID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, job)
}

func (h *Handler) getErrorReport(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	jobID, err := parseUUIDv7Path(r.PathValue("jobId"), "jobId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	res, err := h.service.PresignErrorReport(r.Context(), principal, wsID, jobID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) listMappingTemplates(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	q, ok := httputil.ParseStrictQuery(w, r, "entityKind")
	if !ok {
		return
	}
	var ekPtr *domain.EntityKind
	if raw := strings.TrimSpace(q.Get("entityKind")); raw != "" {
		ek := domain.EntityKind(raw)
		if !ek.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Unsupported entityKind.", map[string]any{"field": "entityKind"})
			return
		}
		ekPtr = &ek
	}

	items, err := h.service.ListMappingTemplates(r.Context(), principal, wsID, ekPtr)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	if items == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

type createMappingTemplateRequest struct {
	EntityKind domain.EntityKind `json:"entityKind"`
	Name       string            `json:"name"`
	Mapping    map[string]string `json:"mapping"`
	Options    map[string]any    `json:"options"`
}

func (h *Handler) createMappingTemplate(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	var req createMappingTemplateRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	saved, err := h.service.CreateMappingTemplate(r.Context(), principal, wsID, application.CreateMappingTemplateInput{
		EntityKind: req.EntityKind,
		Name:       req.Name,
		Mapping:    req.Mapping,
		Options:    req.Options,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, saved)
}

func (h *Handler) deleteMappingTemplate(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Imports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	tplID, err := parseUUIDv7Path(r.PathValue("templateId"), "templateId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	if err := h.service.DeleteMappingTemplate(r.Context(), principal, wsID, tplID); err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) writeMappedError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *httputil.APIError
	if errors.As(err, &apiErr) {
		httputil.WriteAPIError(w, r, apiErr)
		return
	}

	switch {
	case errors.Is(err, wsdomain.ErrForbidden):
		httputil.WriteError(w, r, http.StatusForbidden, httputil.CodeForbiddenPermission, "Insufficient permissions for workspace.", nil)
	case errors.Is(err, wsdomain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), wsdomain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrInvalidFileMagic):
		msg := strings.TrimPrefix(err.Error(), domain.ErrInvalidFileMagic.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "Requested import resource was not found.", nil)
	case errors.Is(err, domain.ErrConflict):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeVersionConflict, "Import state conflict or duplicate mapping template.", nil)
	case errors.Is(err, invdomain.ErrVersionConflict):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeVersionConflict, "Target record was modified concurrently; re-validate and retry.", nil)
	case errors.Is(err, mediadomain.ErrMediaNotConfirmed):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeMediaNotConfirmed, "Referenced media asset does not exist or is not confirmed.", nil)
	case errors.Is(err, domain.ErrStorageUnavailable), errors.Is(err, mediadomain.ErrStorageUnavailable):
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Media storage is not configured.", nil)
	default:
		if h.logger != nil {
			h.logger.Error("imports handler failed",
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
			logger.Error("imports handler missing workspace id in context",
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
			Details: map[string]any{"field": field},
		}
	}
	return id, nil
}
