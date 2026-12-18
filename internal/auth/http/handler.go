package authhttp

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/odiseo0/magatzem-api/internal/auth/application"
	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
)

// Handler exposes Authentik OIDC discovery configuration and caller identity profile endpoints.
type Handler struct {
	service *application.Service
	authMw  func(http.Handler) http.Handler
	logger  *slog.Logger
}

// NewHandler builds an auth HTTP handler.
func NewHandler(service *application.Service, authMw func(http.Handler) http.Handler, logger *slog.Logger) *Handler {
	return &Handler{
		service: service,
		authMw:  authMw,
		logger:  logger,
	}
}

// RegisterRoutes mounts auth endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}

	mux.HandleFunc("GET /v1/auth/config", h.getConfig)
	mux.Handle("GET /v1/auth/me", httputil.Chain(http.HandlerFunc(h.getMe), authMw))
}

func setNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func (h *Handler) getConfig(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	if h.service == nil {
		if h.logger != nil {
			h.logger.Error("auth handler misconfigured: nil service",
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Authentication service is unavailable.", nil)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, h.service.PublicConfig())
}

func (h *Handler) getMe(w http.ResponseWriter, r *http.Request) {
	setNoStore(w)
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	if h.service == nil {
		if h.logger != nil {
			h.logger.Error("auth handler misconfigured: nil service",
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Authentication service is unavailable.", nil)
		return
	}
	principal, ok := httputil.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httputil.WriteError(w, r, http.StatusUnauthorized, httputil.CodeUnauthorized, "Authentication is required.", nil)
		return
	}

	profile, err := h.service.GetProfile(r.Context(), principal)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, profile)
}

func (h *Handler) writeMappedError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, application.ErrForbidden):
		httputil.WriteError(w, r, http.StatusForbidden, httputil.CodeForbiddenPermission, "Only authenticated human users can access /v1/auth/me.", nil)
	case errors.Is(err, application.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "User not found.", nil)
	case errors.Is(err, domain.ErrInvalidToken):
		w.Header().Set("WWW-Authenticate", "Bearer")
		httputil.WriteError(w, r, http.StatusUnauthorized, httputil.CodeUnauthorized, "Invalid or expired bearer token.", nil)
	default:
		if h.logger != nil {
			h.logger.Error("auth handler failed",
				slog.String("error", err.Error()),
				slog.String("request_id", httputil.RequestIDFromContext(r.Context())),
			)
		}
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Internal server error.", nil)
	}
}
