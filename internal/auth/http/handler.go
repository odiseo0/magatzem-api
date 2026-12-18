package authhttp

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/odiseo0/magatzem-api/internal/auth/application"
	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
)

// Handler exposes HTTP endpoints for user authentication.
type Handler struct {
	service *application.Service
	logger  *slog.Logger
}

// NewHandler builds an auth HTTP handler.
func NewHandler(service *application.Service, logger *slog.Logger) *Handler {
	return &Handler{service: service, logger: logger}
}

// RegisterRoutes mounts auth routes on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/auth/login", h.login)
	mux.HandleFunc("POST /v1/auth/refresh", h.refresh)
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type refreshRequest struct {
	RefreshToken string `json:"refreshToken"`
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	var req loginRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	pair, err := h.service.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, pair)
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	var req refreshRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	pair, err := h.service.Refresh(r.Context(), req.RefreshToken)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, pair)
}

func (h *Handler) writeMappedError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *httputil.APIError
	if errors.As(err, &apiErr) {
		httputil.WriteAPIError(w, r, apiErr)
		return
	}
	switch {
	case errors.Is(err, domain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrInvalidCredentials), errors.Is(err, domain.ErrInvalidToken):
		httputil.WriteError(w, r, http.StatusUnauthorized, httputil.CodeUnauthorized, "Authentication failed.", nil)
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
