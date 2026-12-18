package exportshttp

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	analyticsdomain "github.com/odiseo0/magatzem-api/internal/analytics/domain"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/exports/application"
	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// Handler exposes synchronous PDF/template downloads and asynchronous export jobs over /v1/exports*, /v1/imports/templates/{entity}/xlsx, and report PDF routes.
type Handler struct {
	service    *application.Service
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewHandler builds an exports HTTP Handler.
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

// RegisterRoutes mounts export, smart template, and PDF routes on Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	protect := func(req wsdomain.AccessRequirement, fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, req, h.logger))
	}
	humanPerm := func(perm string) wsdomain.AccessRequirement {
		return wsdomain.AccessRequirement{HumanPermission: perm}
	}
	anyExportRead := wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{HumanPermission: wsdomain.PermInventoryRead},
			{HumanPermission: wsdomain.PermAnalyticsRead},
		},
	}

	mux.Handle("GET /v1/imports/templates/{entity}/xlsx", protect(humanPerm(wsdomain.PermInventoryManage), h.downloadTemplate))
	mux.Handle("GET /v1/restock-orders/{orderId}/pdf", protect(humanPerm(wsdomain.PermInventoryRead), h.restockOrderPDF))
	mux.Handle("GET /v1/cycle-counts/{cycleCountId}/pdf", protect(humanPerm(wsdomain.PermInventoryRead), h.cycleCountPDF))
	mux.Handle("GET /v1/analytics/weekly-kpis/pdf", protect(humanPerm(wsdomain.PermAnalyticsRead), h.weeklyKPIsPDF))
	mux.Handle("POST /v1/exports/labels/pdf", protect(humanPerm(wsdomain.PermInventoryRead), h.labelsPDF))
	mux.Handle("POST /v1/exports", protect(anyExportRead, h.createExport))
	mux.Handle("GET /v1/exports/{jobId}", protect(anyExportRead, h.getExport))
	mux.Handle("GET /v1/exports/{jobId}/download", protect(anyExportRead, h.downloadExport))
}

func (h *Handler) downloadTemplate(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	entity := domain.TemplateEntity(strings.TrimSpace(r.PathValue("entity")))
	if !entity.Valid() {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Unsupported template entity.", map[string]any{"field": "entity"})
		return
	}

	xlsxBytes, err := h.service.DownloadImportTemplate(r.Context(), principal, wsID, entity)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	writeBinaryAttachment(w, domain.FormatXLSX.MimeType(), fmt.Sprintf("%s-template.xlsx", entity), xlsxBytes)
}

func (h *Handler) restockOrderPDF(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	orderID, err := parseUUIDv7Path(r.PathValue("orderId"), "orderId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	pdfBytes, err := h.service.RenderRestockOrderPDF(r.Context(), principal, wsID, orderID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	writeBinaryAttachment(w, domain.FormatPDF.MimeType(), fmt.Sprintf("restock-order-%s.pdf", orderID), pdfBytes)
}

func (h *Handler) cycleCountPDF(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	cycleCountID, err := parseUUIDv7Path(r.PathValue("cycleCountId"), "cycleCountId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	pdfBytes, err := h.service.RenderCycleCountPDF(r.Context(), principal, wsID, cycleCountID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	writeBinaryAttachment(w, domain.FormatPDF.MimeType(), fmt.Sprintf("cycle-count-%s.pdf", cycleCountID), pdfBytes)
}

func (h *Handler) weeklyKPIsPDF(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}

	pdfBytes, err := h.service.RenderWeeklyKPIsPDF(r.Context(), principal, wsID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	writeBinaryAttachment(w, domain.FormatPDF.MimeType(), "weekly-kpis.pdf", pdfBytes)
}

type labelsPDFRequest struct {
	Preset      domain.LabelPreset `json:"preset"`
	ItemIDs     []uuid.UUID        `json:"itemIds"`
	LocationIDs []uuid.UUID        `json:"locationIds"`
}

func (h *Handler) labelsPDF(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}

	var req labelsPDFRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	pdfBytes, err := h.service.RenderLabelsPDF(r.Context(), principal, wsID, application.RenderLabelsInput{
		Preset:      req.Preset,
		ItemIDs:     req.ItemIDs,
		LocationIDs: req.LocationIDs,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	writeBinaryAttachment(w, domain.FormatPDF.MimeType(), "labels.pdf", pdfBytes)
}

type createExportRequest struct {
	ReportKind domain.ReportKind    `json:"reportKind"`
	Format     domain.ExportFormat  `json:"format"`
	Delimiter  domain.CSVDelimiter  `json:"delimiter"`
	WindowDays int                  `json:"windowDays"`
	From       *time.Time           `json:"from"`
	To         *time.Time           `json:"to"`
}

func (h *Handler) createExport(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}

	var req createExportRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	job, err := h.service.CreateExportJob(r.Context(), principal, wsID, application.CreateExportInput{
		ReportKind: req.ReportKind,
		Format:     req.Format,
		Params: application.CreateExportParams{
			Delimiter:  req.Delimiter,
			WindowDays: req.WindowDays,
			From:       req.From,
			To:         req.To,
		},
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, job)
}

func (h *Handler) getExport(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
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

	job, err := h.service.GetExportJob(r.Context(), principal, wsID, jobID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, job)
}

func (h *Handler) downloadExport(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Exports service is unavailable.", nil)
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

	res, err := h.service.PresignExportDownload(r.Context(), principal, wsID, jobID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func writeBinaryAttachment(w http.ResponseWriter, contentType, filename string, data []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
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
	case errors.Is(err, analyticsdomain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), analyticsdomain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "Requested export resource was not found.", nil)
	case errors.Is(err, mediadomain.ErrMediaNotConfirmed):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeMediaNotConfirmed, "Referenced media asset does not exist or is not confirmed.", nil)
	case errors.Is(err, domain.ErrPDFUnavailable):
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "PDF rendering service is not configured.", nil)
	case errors.Is(err, domain.ErrStorageUnavailable), errors.Is(err, mediadomain.ErrStorageUnavailable):
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Media storage is not configured.", nil)
	default:
		if h.logger != nil {
			h.logger.Error("exports handler failed",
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
			logger.Error("exports handler missing workspace id in context",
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
