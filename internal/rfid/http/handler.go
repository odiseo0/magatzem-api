package rfidhttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/internal/rfid/application"
	"github.com/odiseo0/magatzem-api/internal/rfid/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// Handler exposes HTTP endpoints for RFID tags and external burst scan sessions (/v1/rfid/*).
type Handler struct {
	tagSvc     *application.Service
	scanSvc    *application.ScanService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewHandler constructs an RFID HTTP Handler.
func NewHandler(
	tagSvc *application.Service,
	scanSvc *application.ScanService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *Handler {
	return &Handler{
		tagSvc:     tagSvc,
		scanSvc:    scanSvc,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts RFID endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	authMw := h.authMw
	if authMw == nil {
		authMw = httputil.Auth(nil, h.logger)
	}
	protect := func(req wsdomain.AccessRequirement, fn http.HandlerFunc) http.Handler {
		return httputil.Chain(fn, authMw, httputil.WorkspaceRBAC(h.authorizer, req, h.logger))
	}

	manageReq := wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryManage,
		IntegrationScope: wsdomain.ScopeInventoryManage,
	}
	lookupReq := wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{HumanPermission: wsdomain.PermInventoryRead, IntegrationScope: wsdomain.ScopeInventoryRead},
			{IntegrationScope: wsdomain.ScopeRFIDIngest},
		},
	}
	ingestReq := wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{HumanPermission: wsdomain.PermInventoryUse, IntegrationScope: wsdomain.ScopeInventoryUse},
			{IntegrationScope: wsdomain.ScopeRFIDIngest},
		},
	}

	mux.Handle("POST /v1/rfid/tags", protect(manageReq, h.createTag))
	mux.Handle("GET /v1/rfid/tags/{epc}", protect(lookupReq, h.lookupByEPC))
	mux.Handle("PATCH /v1/rfid/tags/{tagId}", protect(manageReq, h.updateTag))
	mux.Handle("POST /v1/rfid/scan-sessions", protect(ingestReq, h.ingestScanSession))
}

type createTagReq struct {
	ID         *uuid.UUID        `json:"id"`
	EPC        string            `json:"epc"`
	TID        *string           `json:"tid"`
	TagType    domain.TagType    `json:"tagType"`
	TargetType domain.TargetType `json:"targetType"`
	ItemID     *uuid.UUID        `json:"itemId"`
	ItemUOMID  *uuid.UUID        `json:"itemUomId"`
	BatchID    *uuid.UUID        `json:"batchId"`
	LocationID *uuid.UUID        `json:"locationId"`
	Status     *domain.TagStatus `json:"status"`
}

func (h *Handler) createTag(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.tagSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "RFID service is unavailable.", nil)
		return
	}

	var req createTagReq
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	created, err := h.tagSvc.Create(r.Context(), principal, wsID, application.CreateTagInput{
		ID:         req.ID,
		EPC:        req.EPC,
		TID:        req.TID,
		TagType:    req.TagType,
		TargetType: req.TargetType,
		ItemID:     req.ItemID,
		ItemUOMID:  req.ItemUOMID,
		BatchID:    req.BatchID,
		LocationID: req.LocationID,
		Status:     req.Status,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

func (h *Handler) lookupByEPC(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	if h.tagSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "RFID service is unavailable.", nil)
		return
	}
	tag, err := h.tagSvc.LookupByEPC(r.Context(), principal, wsID, r.PathValue("epc"))
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, tag)
}

type updateTagReq struct {
	ExpectedVersion *int                         `json:"expectedVersion"`
	EPC             jsonOptional[string]            `json:"epc"`
	TID             jsonOptional[string]            `json:"tid"`
	TagType         jsonOptional[domain.TagType]    `json:"tagType"`
	TargetType      jsonOptional[domain.TargetType] `json:"targetType"`
	ItemID          jsonOptional[uuid.UUID]         `json:"itemId"`
	ItemUOMID       jsonOptional[uuid.UUID]         `json:"itemUomId"`
	BatchID         jsonOptional[uuid.UUID]         `json:"batchId"`
	LocationID      jsonOptional[uuid.UUID]         `json:"locationId"`
	Status          jsonOptional[domain.TagStatus]  `json:"status"`
}

type jsonOptional[T any] struct {
	Set   bool
	Value *T
}

func (o *jsonOptional[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		o.Value = nil
		return nil
	}
	var v T
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON token")
	}
	o.Value = &v
	return nil
}

func (h *Handler) updateTag(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.tagSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "RFID service is unavailable.", nil)
		return
	}
	tagID, err := parseUUIDv7Path(r.PathValue("tagId"), "tagId")
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}

	var req updateTagReq
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "expectedVersion is required and must be >= 1.", map[string]any{"field": "expectedVersion"})
		return
	}

	if req.EPC.Set && req.EPC.Value == nil {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "epc cannot be null.", map[string]any{"field": "epc"})
		return
	}
	if req.TagType.Set && req.TagType.Value == nil {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "tagType cannot be null.", map[string]any{"field": "tagType"})
		return
	}
	if req.TargetType.Set && req.TargetType.Value == nil {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "targetType cannot be null.", map[string]any{"field": "targetType"})
		return
	}
	if req.Status.Set && req.Status.Value == nil {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "status cannot be null.", map[string]any{"field": "status"})
		return
	}

	in := application.UpdateTagInput{
		ExpectedVersion: *req.ExpectedVersion,
		EPC:             req.EPC.Value,
		TagType:         req.TagType.Value,
		TargetType:      req.TargetType.Value,
		Status:          req.Status.Value,
	}
	if req.TID.Set {
		if req.TID.Value == nil {
			in.ClearTID = true
		} else {
			in.TID = req.TID.Value
		}
	}
	if req.ItemID.Set {
		if req.ItemID.Value == nil {
			in.ClearItemID = true
		} else {
			in.ItemID = req.ItemID.Value
		}
	}
	if req.ItemUOMID.Set {
		if req.ItemUOMID.Value == nil {
			in.ClearItemUOMID = true
		} else {
			in.ItemUOMID = req.ItemUOMID.Value
		}
	}
	if req.BatchID.Set {
		if req.BatchID.Value == nil {
			in.ClearBatchID = true
		} else {
			in.BatchID = req.BatchID.Value
		}
	}
	if req.LocationID.Set {
		if req.LocationID.Value == nil {
			in.ClearLocationID = true
		} else {
			in.LocationID = req.LocationID.Value
		}
	}

	updated, err := h.tagSvc.Update(r.Context(), principal, wsID, tagID, in)
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}

type ingestScanSessionReq struct {
	OperationID      *uuid.UUID              `json:"operationId"`
	SourceApp        string                  `json:"sourceApp"`
	ReaderID         string                  `json:"readerId"`
	AntennaID        *string                 `json:"antennaId"`
	CaptureMethod    invdomain.CaptureMethod `json:"captureMethod"`
	Direction        domain.ScanDirection    `json:"direction"`
	LocationID       uuid.UUID               `json:"locationId"`
	TargetLocationID *uuid.UUID              `json:"targetLocationId"`
	CapturedAt       *time.Time              `json:"capturedAt"`
	Reads            []domain.ScanReadInput  `json:"reads"`
}

func (h *Handler) ingestScanSession(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.scanSvc == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "RFID scan service is unavailable.", nil)
		return
	}

	var req ingestScanSessionReq
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	if req.OperationID != nil && !domain.IsValidUUIDv7(*req.OperationID) {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "operationId must be a valid UUIDv7.", map[string]any{"field": "operationId"})
		return
	}
	rawHeader, present, duplicate := httputil.SingleHeader(r, "Idempotency-Key")
	if duplicate {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Idempotency-Key header must not be duplicated.", map[string]any{"field": "Idempotency-Key"})
		return
	}
	opID := uuid.Nil
	if req.OperationID != nil {
		opID = *req.OperationID
	}
	if present {
		rawKey := strings.TrimSpace(rawHeader)
		if rawKey == "" {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Idempotency-Key header must be a valid UUIDv7.", map[string]any{"field": "Idempotency-Key"})
			return
		}
		headerOpID, keyErr := parseUUIDv7Path(rawKey, "Idempotency-Key")
		if keyErr != nil {
			h.writeMappedError(w, r, keyErr)
			return
		}
		if req.OperationID == nil {
			opID = headerOpID
		} else if *req.OperationID != headerOpID {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Idempotency-Key does not match operationId.", map[string]any{"field": "operationId"})
			return
		}
	}

	res, err := h.scanSvc.IngestScanSession(r.Context(), principal, wsID, application.IngestScanSessionInput{
		OperationID:      opID,
		SourceApp:        req.SourceApp,
		ReaderID:         req.ReaderID,
		AntennaID:        req.AntennaID,
		CaptureMethod:    req.CaptureMethod,
		Direction:        req.Direction,
		LocationID:       req.LocationID,
		TargetLocationID: req.TargetLocationID,
		CapturedAt:       req.CapturedAt,
		Reads:            req.Reads,
	})
	if err != nil {
		h.writeMappedError(w, r, err)
		return
	}
	if res.IdempotentReplay {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) writeMappedError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *httputil.APIError
	if errors.As(err, &apiErr) {
		httputil.WriteAPIError(w, r, apiErr)
		return
	}

	var ruleErr *domain.RuleError
	if errors.As(err, &ruleErr) {
		status := http.StatusBadRequest
		if ruleErr.Unprocessable {
			status = http.StatusUnprocessableEntity
		}
		var details map[string]any
		if ruleErr.Field != "" {
			details = map[string]any{"field": ruleErr.Field}
		}
		httputil.WriteError(w, r, status, httputil.CodeValidationError, ruleErr.Message, details)
		return
	}
	var invRuleErr *invdomain.RuleError
	if errors.As(err, &invRuleErr) {
		status := http.StatusBadRequest
		if invRuleErr.Unprocessable {
			status = http.StatusUnprocessableEntity
		}
		var details map[string]any
		if invRuleErr.Field != "" {
			details = map[string]any{"field": invRuleErr.Field}
		}
		httputil.WriteError(w, r, status, httputil.CodeValidationError, invRuleErr.Message, details)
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
	case errors.Is(err, invdomain.ErrValidation):
		msg := strings.TrimPrefix(err.Error(), invdomain.ErrValidation.Error()+": ")
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, msg, nil)
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, invdomain.ErrNotFound):
		httputil.WriteError(w, r, http.StatusNotFound, httputil.CodeNotFound, "RFID resource not found.", nil)
	case errors.Is(err, domain.ErrVersionConflict), errors.Is(err, invdomain.ErrVersionConflict):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeVersionConflict, "RFID tag version conflict.", nil)
	case errors.Is(err, domain.ErrDuplicateEPC), errors.Is(err, invdomain.ErrDuplicateEPC):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeDuplicateEPC, "RFID EPC or TID is already assigned in the workspace.", nil)
	case errors.Is(err, invdomain.ErrMediaNotConfirmed):
		httputil.WriteError(w, r, http.StatusConflict, httputil.CodeMediaNotConfirmed, "Referenced media asset is not confirmed as ready.", nil)
	default:
		if h.logger != nil {
			h.logger.Error("rfid handler failed",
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
			logger.Error("rfid handler missing workspace id in context",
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
