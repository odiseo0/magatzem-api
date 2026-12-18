package mediahttp

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/media/application"
	"github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// Handler exposes presigned Garage S3 media endpoints over HTTP /v1/media/*.
type Handler struct {
	service    *application.Service
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewHandler builds a media HTTP handler.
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

// RegisterRoutes mounts media endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	protect := func(req wsdomain.AccessRequirement, fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, req, h.logger))
	}

	uploadReq := wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{HumanPermission: wsdomain.PermInventoryUse},
			{HumanPermission: wsdomain.PermInventoryManage},
		},
	}
	confirmReq := uploadReq
	downloadReq := wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryRead,
		IntegrationScope: wsdomain.ScopeInventoryRead,
	}

	mux.Handle("POST /v1/media/presign-upload", protect(uploadReq, h.presignUpload))
	mux.Handle("POST /v1/media/{mediaId}/confirm", protect(confirmReq, h.confirm))
	mux.Handle("GET /v1/media/{mediaId}/presign-download", protect(downloadReq, h.presignDownload))
}

type presignUploadRequest struct {
	MediaID  *uuid.UUID     `json:"mediaId"`
	Purpose  domain.Purpose `json:"purpose"`
	MimeType string         `json:"mimeType"`
	ByteSize int64          `json:"byteSize"`
	SHA256   *string        `json:"sha256"`
}

func (h *Handler) presignUpload(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Media service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}

	var req presignUploadRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	res, err := h.service.PresignUpload(r.Context(), principal, wsID, application.PresignUploadInput{
		MediaID:  req.MediaID,
		Purpose:  req.Purpose,
		MimeType: req.MimeType,
		ByteSize: req.ByteSize,
		SHA256:   req.SHA256,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, res)
}

func (h *Handler) confirm(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Media service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	mediaID, err := parseUUIDv7Path(r.PathValue("mediaId"), "mediaId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	asset, err := h.service.Confirm(r.Context(), principal, wsID, mediaID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, asset)
}

func (h *Handler) presignDownload(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Media service is unavailable.", nil)
		return
	}
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	mediaID, err := parseUUIDv7Path(r.PathValue("mediaId"), "mediaId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	res, err := h.service.PresignDownload(r.Context(), principal, wsID, mediaID)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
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
	case errors.Is(err, domain.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "Media asset not found.", nil)
	case errors.Is(err, domain.ErrConflict):
		httputil.WriteError(w, r, http.StatusUnprocessableEntity, httputil.CodeValidationError, "Media asset with this mediaId already exists.", map[string]any{"field": "mediaId"})
	case errors.Is(err, domain.ErrMediaNotConfirmed):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeMediaNotConfirmed, "Referenced media asset does not exist or is not confirmed.", nil)
	case errors.Is(err, domain.ErrStorageUnavailable):
		httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Media storage is not configured.", nil)
	default:
		if h.logger != nil {
			h.logger.Error("media handler failed",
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
			logger.Error("media handler missing workspace id in context",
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
