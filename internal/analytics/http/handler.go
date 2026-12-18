package analyticshttp

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/analytics/application"
	"github.com/odiseo0/magatzem-api/internal/analytics/domain"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// Handler exposes HTTP endpoints for weekly KPIs, ABC classification, and ROP/EOQ recommendations.
type Handler struct {
	service    *application.Service
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewHandler constructs an analytics HTTP Handler.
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

// RegisterRoutes mounts analytics endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	protect := func(fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, application.AnalyticsReadAccess, h.logger))
	}

	mux.Handle("GET /v1/analytics/weekly-kpis", protect(h.weeklyKPIs))
	mux.Handle("GET /v1/analytics/abc", protect(h.abc))
	mux.Handle("GET /v1/analytics/replenishment-recommendations", protect(h.replenishment))
}

func (h *Handler) weeklyKPIs(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Analytics service is unavailable.", nil)
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	res, err := h.service.WeeklyKPIs(r.Context(), principal, wsID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) abc(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Analytics service is unavailable.", nil)
		return
	}

	q, ok := httputil.ParseStrictQuery(w, r, "windowDays")
	if !ok {
		return
	}
	windowDays := 90
	if vals, has := q["windowDays"]; has {
		if len(vals) != 1 || strings.TrimSpace(vals[0]) == "" {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "windowDays must be 90 or 180.", map[string]any{"field": "windowDays"})
			return
		}
		v, err := strconv.Atoi(strings.TrimSpace(vals[0]))
		if err != nil || (v != 90 && v != 180) {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "windowDays must be 90 or 180.", map[string]any{"field": "windowDays"})
			return
		}
		windowDays = v
	}

	res, err := h.service.ABC(r.Context(), principal, wsID, windowDays)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) replenishment(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Analytics service is unavailable.", nil)
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	items, err := h.service.ReplenishmentRecommendations(r.Context(), principal, wsID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) writeMappedError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, wsdomain.ErrForbidden):
		httputil.WriteError(w, r, http.StatusForbidden, httputil.CodeForbiddenPermission, "Insufficient permissions for workspace.", nil)
	case errors.Is(err, wsdomain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), wsdomain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	default:
		if h.logger != nil {
			h.logger.Error("analytics handler failed",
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
			logger.Error("analytics handler missing workspace id in context",
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Workspace context unavailable.", nil)
		return authdomain.Principal{}, uuid.Nil, false
	}
	return principal, wsID, true
}
