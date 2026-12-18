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

// RestockHandler exposes supplier restock suggestions, order management, and blind receiving endpoints.
type RestockHandler struct {
	service    *application.RestockService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewRestockHandler constructs a RestockHandler.
func NewRestockHandler(
	service *application.RestockService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *RestockHandler {
	return &RestockHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts restock endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *RestockHandler) RegisterRoutes(mux *http.ServeMux) {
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
	// Human-only for writes because created_by_user_id is NOT NULL.
	humanManageReq := wsdomain.AccessRequirement{
		HumanPermission: wsdomain.PermInventoryManage,
	}
	humanUseReq := wsdomain.AccessRequirement{
		HumanPermission: wsdomain.PermInventoryUse,
	}

	mux.Handle("GET /v1/restock/suggestions", protect(readReq, h.suggestions))
	mux.Handle("GET /v1/restock-orders", protect(readReq, h.list))
	mux.Handle("POST /v1/restock-orders", protect(humanManageReq, h.create))
	mux.Handle("PUT /v1/restock-orders/{orderId}", protect(humanManageReq, h.update))
	mux.Handle("POST /v1/restock-orders/{orderId}/send", protect(humanManageReq, h.send))
	mux.Handle("POST /v1/restock-orders/{orderId}/receive", protect(humanUseReq, h.receive))
}

func (h *RestockHandler) suggestions(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Restock service is unavailable.", nil)
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	groups, err := h.service.Suggestions(r.Context(), principal, wsID)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (h *RestockHandler) list(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Restock service is unavailable.", nil)
		return
	}
	q, ok := httputil.ParseStrictQuery(w, r, "status", "supplierId", "page", "limit")
	if !ok {
		return
	}
	page, limit, err := parsePaginationQuery(q)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	in := application.ListRestockOrdersInput{Page: page, Limit: limit}
	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.RestockOrderStatus(rawStatus)
		if !st.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid status filter.", map[string]any{"field": "status"})
			return
		}
		in.Status = &st
	}
	if rawSup := strings.TrimSpace(q.Get("supplierId")); rawSup != "" {
		supID, err := parseUUIDv7Path(rawSup, "supplierId")
		if err != nil {
			writeMappedError(w, r, h.logger, err)
			return
		}
		in.SupplierID = &supID
	}

	res, err := h.service.List(r.Context(), principal, wsID, in)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

type restockOrderItemReq struct {
	ID                    *uuid.UUID `json:"id"`
	ItemID                uuid.UUID  `json:"itemId"`
	DestinationLocationID *uuid.UUID `json:"destinationLocationId"`
	RequestedQty          int        `json:"requestedQty"`
	UnitCost              *string    `json:"unitCost"`
	Currency              *string    `json:"currency"`
	BatchCode             *string    `json:"batchCode"`
	ExpiresAt             *string    `json:"expiresAt"`
}

type createRestockOrderReq struct {
	ID             *uuid.UUID            `json:"id"`
	SupplierID     *uuid.UUID            `json:"supplierId"`
	BlindReceiving *bool                 `json:"blindReceiving"`
	Notes          *string               `json:"notes"`
	Items          []restockOrderItemReq `json:"items"`
}

func (h *RestockHandler) create(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Restock service is unavailable.", nil)
		return
	}

	var req createRestockOrderReq
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	created, err := h.service.Create(r.Context(), principal, wsID, application.CreateRestockOrderInput{
		ID:             req.ID,
		SupplierID:     req.SupplierID,
		BlindReceiving: req.BlindReceiving,
		Notes:          req.Notes,
		Items:          toAppRestockItems(req.Items),
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

type updateRestockOrderReq struct {
	ExpectedVersion *int                              `json:"expectedVersion"`
	SupplierID      jsonOptional[uuid.UUID]           `json:"supplierId"`
	BlindReceiving  jsonOptional[bool]                `json:"blindReceiving"`
	Notes           jsonOptional[string]              `json:"notes"`
	Status          jsonOptional[domain.RestockOrderStatus]  `json:"status"`
	Items           jsonOptional[[]restockOrderItemReq]      `json:"items"`
}

func (h *RestockHandler) update(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Restock service is unavailable.", nil)
		return
	}
	orderID, err := parseUUIDv7Path(r.PathValue("orderId"), "orderId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req updateRestockOrderReq
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "expectedVersion is required and must be >= 1.", map[string]any{"field": "expectedVersion"})
		return
	}

	if req.BlindReceiving.Set && req.BlindReceiving.Value == nil {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "blindReceiving cannot be null.", map[string]any{"field": "blindReceiving"})
		return
	}
	if req.Status.Set && req.Status.Value == nil {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "status cannot be null.", map[string]any{"field": "status"})
		return
	}

	in := application.UpdateRestockOrderInput{
		ExpectedVersion: *req.ExpectedVersion,
		SupplierID:      req.SupplierID.toDomain(),
		BlindReceiving:  req.BlindReceiving.Value,
		Notes:           req.Notes.toDomain(),
		Status:          req.Status.Value,
	}
	if req.Items.Set {
		in.HasItems = true
		if req.Items.Value != nil {
			in.Items = toAppRestockItems(*req.Items.Value)
		}
	}

	updated, err := h.service.Update(r.Context(), principal, wsID, orderID, in)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}

type sendRestockOrderReq struct {
	ExpectedVersion *int `json:"expectedVersion"`
}

func (h *RestockHandler) send(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Restock service is unavailable.", nil)
		return
	}
	orderID, err := parseUUIDv7Path(r.PathValue("orderId"), "orderId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req sendRestockOrderReq
	if err := httputil.DecodeOptionalJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	sent, err := h.service.Send(r.Context(), principal, wsID, orderID, req.ExpectedVersion)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, sent)
}

type receiveRestockLineReq struct {
	OrderItemID           *uuid.UUID           `json:"orderItemId"`
	ItemID                *uuid.UUID           `json:"itemId"`
	DestinationLocationID *uuid.UUID           `json:"destinationLocationId"`
	CountedQty            *int                 `json:"countedQty"`
	ReceivedQty           *int                 `json:"receivedQty"`
	CaptureMethod         domain.CaptureMethod `json:"captureMethod"`
	UnitCost              *string              `json:"unitCost"`
	Currency              *string              `json:"currency"`
	BatchCode             *string              `json:"batchCode"`
	ExpiresAt             *string              `json:"expiresAt"`
	OperationID           *uuid.UUID           `json:"operationId"`
}

type receiveRestockOrderReq struct {
	ExpectedVersion *int                    `json:"expectedVersion"`
	Lines           []receiveRestockLineReq `json:"lines"`
	OperationID     *uuid.UUID              `json:"operationId"`
}

func (h *RestockHandler) receive(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if h.service == nil {
		httputil.WriteError(w, r, http.StatusInternalServerError, httputil.CodeInternalError, "Restock service is unavailable.", nil)
		return
	}
	orderID, err := parseUUIDv7Path(r.PathValue("orderId"), "orderId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	var req receiveRestockOrderReq
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	lines := make([]application.ReceiveRestockLineInput, 0, len(req.Lines))
	for _, l := range req.Lines {
		lines = append(lines, application.ReceiveRestockLineInput{
			OrderItemID:           l.OrderItemID,
			ItemID:                l.ItemID,
			DestinationLocationID: l.DestinationLocationID,
			CountedQty:            l.CountedQty,
			ReceivedQty:           l.ReceivedQty,
			CaptureMethod:         l.CaptureMethod,
			UnitCost:              l.UnitCost,
			Currency:              l.Currency,
			BatchCode:             l.BatchCode,
			ExpiresAt:             l.ExpiresAt,
			OperationID:           l.OperationID,
		})
	}

	opID, ok := resolveOperationID(w, r, req.OperationID)
	if !ok {
		return
	}

	res, err := h.service.Receive(r.Context(), principal, wsID, orderID, application.ReceiveRestockOrderInput{
		ExpectedVersion: req.ExpectedVersion,
		Lines:           lines,
		OperationID:     opID,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if res.IdempotentReplay {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func toAppRestockItems(items []restockOrderItemReq) []application.RestockOrderItemInput {
	out := make([]application.RestockOrderItemInput, 0, len(items))
	for _, it := range items {
		out = append(out, application.RestockOrderItemInput{
			ID:                    it.ID,
			ItemID:                it.ItemID,
			DestinationLocationID: it.DestinationLocationID,
			RequestedQty:          it.RequestedQty,
			UnitCost:              it.UnitCost,
			Currency:              it.Currency,
			BatchCode:             it.BatchCode,
			ExpiresAt:             it.ExpiresAt,
		})
	}
	return out
}
