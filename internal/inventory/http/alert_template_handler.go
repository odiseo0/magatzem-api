package invhttp

import (
	"log/slog"
	"net/http"

	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// AlertTemplateHandler exposes GET /v1/alerts/summary and POST /v1/templates/{profile}/apply.
type AlertTemplateHandler struct {
	service    *application.AlertTemplateService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewAlertTemplateHandler constructs an AlertTemplateHandler.
func NewAlertTemplateHandler(
	service *application.AlertTemplateService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *AlertTemplateHandler {
	return &AlertTemplateHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts alerts and starter template endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *AlertTemplateHandler) RegisterRoutes(mux *http.ServeMux) {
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

	mux.Handle("GET /v1/alerts/summary", protect(readReq, h.alertsSummary))
	mux.Handle("POST /v1/templates/{profile}/apply", protect(manageReq, h.applyTemplate))
}

func (h *AlertTemplateHandler) alertsSummary(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Alert service is unavailable.", nil)
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	res, err := h.service.GetAlertsSummary(r.Context(), principal, wsID)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func (h *AlertTemplateHandler) applyTemplate(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Template service is unavailable.", nil)
		return
	}
	res, err := h.service.ApplyTemplate(r.Context(), principal, wsID, r.PathValue("profile"))
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}
