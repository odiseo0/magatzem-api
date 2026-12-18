package invhttp

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// MovementHandler exposes HTTP endpoints for Kardex movements, item batch listings, and batch quarantine.
type MovementHandler struct {
	service    *application.MovementService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewMovementHandler constructs a MovementHandler.
func NewMovementHandler(
	service *application.MovementService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *MovementHandler {
	return &MovementHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts Kardex and batch endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *MovementHandler) RegisterRoutes(mux *http.ServeMux) {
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
	useOrManageReq := wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{
				HumanPermission:  wsdomain.PermInventoryUse,
				IntegrationScope: wsdomain.ScopeInventoryUse,
			},
			{
				HumanPermission:  wsdomain.PermInventoryManage,
				IntegrationScope: wsdomain.ScopeInventoryManage,
			},
		},
	}
	manageReq := wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryManage,
		IntegrationScope: wsdomain.ScopeInventoryManage,
	}

	mux.Handle("POST /v1/movements", protect(useOrManageReq, h.recordMovement))
	mux.Handle("GET /v1/items/{itemId}/movements", protect(readReq, h.listItemMovements))
	mux.Handle("GET /v1/items/{itemId}/batches", protect(readReq, h.listItemBatches))
	mux.Handle("POST /v1/batches/{batchId}/quarantine", protect(manageReq, h.quarantineBatch))
	mux.Handle("POST /v1/batches/{batchId}/release", protect(manageReq, h.releaseBatch))
}

type recordMovementRequest struct {
	ItemID           uuid.UUID            `json:"itemId"`
	LocationID       uuid.UUID            `json:"locationId"`
	TargetLocationID *uuid.UUID           `json:"targetLocationId"`
	MovementKind     domain.MovementKind  `json:"movementKind"`
	CaptureMethod    domain.CaptureMethod `json:"captureMethod"`
	QtyDelta         int                  `json:"qtyDelta"`
	BatchID          *uuid.UUID           `json:"batchId"`
	BatchCode        *string              `json:"batchCode"`
	ExpiresAt        *string              `json:"expiresAt"`
	NewAssetStatus   *domain.AssetStatus  `json:"newAssetStatus"`
	UnitCost         *string              `json:"unitCost"`
	UnitSalePrice    *string              `json:"unitSalePrice"`
	Currency         *string              `json:"currency"`
	Reason           *string              `json:"reason"`
	RFIDTagID        *uuid.UUID           `json:"rfidTagId"`
	OperationID      *uuid.UUID           `json:"operationId"`
	OccurredAt       *time.Time           `json:"occurredAt"`
}

func (h *MovementHandler) recordMovement(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	var req recordMovementRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	opID := req.OperationID
	if rawIdem := strings.TrimSpace(r.Header.Get("Idempotency-Key")); rawIdem != "" {
		hdrID, err := parseUUIDv7Path(rawIdem, "Idempotency-Key")
		if err != nil {
			writeMappedError(w, r, h.logger, err)
			return
		}
		if opID != nil && *opID != hdrID {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Idempotency-Key header does not match operationId in body.", map[string]any{"field": "operationId"})
			return
		}
		if opID == nil {
			opID = &hdrID
		}
	}

	res, err := h.service.Record(r.Context(), principal, wsID, application.RecordMovementInput{
		ItemID:           req.ItemID,
		LocationID:       req.LocationID,
		TargetLocationID: req.TargetLocationID,
		MovementKind:     req.MovementKind,
		CaptureMethod:    req.CaptureMethod,
		QtyDelta:         req.QtyDelta,
		BatchID:          req.BatchID,
		BatchCode:        req.BatchCode,
		ExpiresAt:        req.ExpiresAt,
		NewAssetStatus:   req.NewAssetStatus,
		UnitCost:         req.UnitCost,
		UnitSalePrice:    req.UnitSalePrice,
		Currency:         req.Currency,
		Reason:           req.Reason,
		RFIDTagID:        req.RFIDTagID,
		OperationID:      opID,
		OccurredAt:       req.OccurredAt,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	status := http.StatusCreated
	if res.IdempotentReplay {
		status = http.StatusOK
		w.Header().Set("Idempotent-Replayed", "true")
	}
	httputil.WriteJSON(w, status, res)
}

func (h *MovementHandler) listItemMovements(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	itemID, err := parseUUIDv7Path(r.PathValue("itemId"), "itemId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	page, limit, err := parsePagination(r)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	q := r.URL.Query()
	in := application.ListItemMovementsInput{
		Page:  page,
		Limit: limit,
	}
	if rawLoc := strings.TrimSpace(q.Get("locationId")); rawLoc != "" {
		locID, err := parseUUIDv7Path(rawLoc, "locationId")
		if err != nil {
			writeMappedError(w, r, h.logger, err)
			return
		}
		in.LocationID = &locID
	}
	if rawBatch := strings.TrimSpace(q.Get("batchId")); rawBatch != "" {
		bID, err := parseUUIDv7Path(rawBatch, "batchId")
		if err != nil {
			writeMappedError(w, r, h.logger, err)
			return
		}
		in.BatchID = &bID
	}
	if rawKind := strings.TrimSpace(q.Get("movementKind")); rawKind != "" {
		mk := domain.MovementKind(rawKind)
		if !mk.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid movementKind filter.", map[string]any{"field": "movementKind"})
			return
		}
		in.MovementKind = &mk
	}

	res, err := h.service.ListItemMovements(r.Context(), principal, wsID, itemID, in)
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

func (h *MovementHandler) listItemBatches(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	itemID, err := parseUUIDv7Path(r.PathValue("itemId"), "itemId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	page, limit, err := parsePagination(r)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	q := r.URL.Query()
	in := application.ListItemBatchesInput{
		Page:  page,
		Limit: limit,
	}
	if rawLoc := strings.TrimSpace(q.Get("locationId")); rawLoc != "" {
		locID, err := parseUUIDv7Path(rawLoc, "locationId")
		if err != nil {
			writeMappedError(w, r, h.logger, err)
			return
		}
		in.LocationID = &locID
	}
	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.BatchStatus(rawStatus)
		if !st.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid status filter.", map[string]any{"field": "status"})
			return
		}
		in.Status = &st
	}

	res, err := h.service.ListItemBatches(r.Context(), principal, wsID, itemID, in)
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

type quarantineBatchRequest struct {
	ExpectedVersion  *int   `json:"expectedVersion"`
	QuarantineReason string `json:"quarantineReason"`
}

func (h *MovementHandler) quarantineBatch(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	batchID, err := parseUUIDv7Path(r.PathValue("batchId"), "batchId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req quarantineBatchRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "expectedVersion is required and must be >= 1.", map[string]any{"field": "expectedVersion"})
		return
	}

	updated, err := h.service.QuarantineBatch(r.Context(), principal, wsID, batchID, application.QuarantineBatchInput{
		ExpectedVersion:  *req.ExpectedVersion,
		QuarantineReason: req.QuarantineReason,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}

type releaseBatchRequest struct {
	ExpectedVersion *int `json:"expectedVersion"`
}

func (h *MovementHandler) releaseBatch(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	batchID, err := parseUUIDv7Path(r.PathValue("batchId"), "batchId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req releaseBatchRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "expectedVersion is required and must be >= 1.", map[string]any{"field": "expectedVersion"})
		return
	}

	updated, err := h.service.ReleaseBatch(r.Context(), principal, wsID, batchID, application.ReleaseBatchInput{
		ExpectedVersion: *req.ExpectedVersion,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}
