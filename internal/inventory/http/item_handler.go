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

// ItemHandler exposes HTTP endpoints for catalog items and Multi-UOM conversions.
type ItemHandler struct {
	service    *application.ItemService
	authMw     func(http.Handler) http.Handler
	authorizer httputil.WorkspaceAuthorizer
	logger     *slog.Logger
}

// NewItemHandler constructs an ItemHandler.
func NewItemHandler(
	service *application.ItemService,
	authMw func(http.Handler) http.Handler,
	authorizer httputil.WorkspaceAuthorizer,
	logger *slog.Logger,
) *ItemHandler {
	return &ItemHandler{
		service:    service,
		authMw:     authMw,
		authorizer: authorizer,
		logger:     logger,
	}
}

// RegisterRoutes mounts item catalog endpoints on a Go 1.22+ ServeMux.
// Source: https://pkg.go.dev/net/http#ServeMux
func (h *ItemHandler) RegisterRoutes(mux *http.ServeMux) {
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

	mux.Handle("GET /v1/items", protect(readReq, h.listItems))
	mux.Handle("GET /v1/items/lookup", protect(readReq, h.lookupItem))
	mux.Handle("GET /v1/items/{itemId}", protect(readReq, h.getItemDetail))
	mux.Handle("POST /v1/items", protect(manageReq, h.createItem))
	mux.Handle("PATCH /v1/items/{itemId}", protect(manageReq, h.updateItem))
}

func (h *ItemHandler) listItems(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	q, ok := httputil.ParseStrictQuery(w, r, "q", "category", "itemKind", "status", "locationId", "alertStatus", "page", "limit")
	if !ok {
		return
	}
	page, limit, err := parsePaginationQuery(q)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	in := application.ListItemsInput{
		Query:    q.Get("q"),
		Category: q.Get("category"),
		Page:     page,
		Limit:    limit,
	}
	if rawKind := strings.TrimSpace(q.Get("itemKind")); rawKind != "" {
		ik := domain.ItemKind(rawKind)
		if !ik.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid itemKind filter.", map[string]any{"field": "itemKind"})
			return
		}
		in.ItemKind = &ik
	}
	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.RecordStatus(rawStatus)
		if !st.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid status filter.", map[string]any{"field": "status"})
			return
		}
		in.Status = &st
	}
	if rawLoc := strings.TrimSpace(q.Get("locationId")); rawLoc != "" {
		locID, err := parseUUIDv7Path(rawLoc, "locationId")
		if err != nil {
			writeMappedError(w, r, h.logger, err)
			return
		}
		in.LocationID = &locID
	}
	if rawAlert := strings.TrimSpace(q.Get("alertStatus")); rawAlert != "" {
		as := domain.ItemAlertStatus(rawAlert)
		if !as.Valid() {
			httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "Invalid alertStatus filter.", map[string]any{"field": "alertStatus"})
			return
		}
		in.AlertStatus = &as
	}

	res, err := h.service.List(r.Context(), principal, wsID, in)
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

func (h *ItemHandler) lookupItem(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	q, ok := httputil.ParseStrictQuery(w, r, "barcode", "qrToken")
	if !ok {
		return
	}
	res, err := h.service.Lookup(r.Context(), principal, wsID, q.Get("barcode"), q.Get("qrToken"))
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, res)
}

func (h *ItemHandler) getItemDetail(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}
	if _, ok := httputil.ParseStrictQuery(w, r); !ok {
		return
	}
	itemID, err := parseUUIDv7Path(r.PathValue("itemId"), "itemId")
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	detail, err := h.service.GetDetail(r.Context(), principal, wsID, itemID)
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, detail)
}

type itemUOMRequest struct {
	ID           *uuid.UUID          `json:"id"`
	UOMCode      string              `json:"uomCode"`
	UOMLabel     string              `json:"uomLabel"`
	FactorToBase int                 `json:"factorToBase"`
	Barcode      *string             `json:"barcode"`
	UsageRole    domain.UOMUsageRole `json:"usageRole"`
}

func toApplicationUOMs(reqs []itemUOMRequest) []application.ItemUOMWriteInput {
	if reqs == nil {
		return nil
	}
	out := make([]application.ItemUOMWriteInput, 0, len(reqs))
	for _, u := range reqs {
		out = append(out, application.ItemUOMWriteInput{
			ID:           u.ID,
			UOMCode:      u.UOMCode,
			UOMLabel:     u.UOMLabel,
			FactorToBase: u.FactorToBase,
			Barcode:      u.Barcode,
			UsageRole:    u.UsageRole,
		})
	}
	return out
}

type createItemRequest struct {
	ID                  *uuid.UUID           `json:"id"`
	SKU                 *string              `json:"sku"`
	Barcode             *string              `json:"barcode"`
	QRToken             *string              `json:"qrToken"`
	Name                string               `json:"name"`
	PhotoMediaID        *uuid.UUID           `json:"photoMediaId"`
	TemplateItemCode    *string              `json:"templateItemCode"`
	ItemKind            domain.ItemKind      `json:"itemKind"`
	Category            string               `json:"category"`
	CustomAttributes    map[string]any       `json:"customAttributes"`
	BaseUnit            domain.BaseUnit      `json:"baseUnit"`
	PackSizeNote        *string              `json:"packSizeNote"`
	MinStock            int                  `json:"minStock"`
	ParLevel            int                  `json:"parLevel"`
	SafetyStockDays     int                  `json:"safetyStockDays"`
	OrderingCost        *string              `json:"orderingCost"`
	HoldingCostAnnual   *string              `json:"holdingCostAnnual"`
	PreferredSupplierID *uuid.UUID           `json:"preferredSupplierId"`
	DefaultLocationID   *uuid.UUID           `json:"defaultLocationId"`
	AssetStatus         *domain.AssetStatus  `json:"assetStatus"`
	MaintenanceNotes    *string              `json:"maintenanceNotes"`
	NextMaintenanceDate *string              `json:"nextMaintenanceDate"`
	LastUnitCost        *string              `json:"lastUnitCost"`
	LastSalePrice       *string              `json:"lastSalePrice"`
	Currency            *string              `json:"currency"`
	Notes               *string              `json:"notes"`
	Status              *domain.RecordStatus `json:"status"`
	UOMs                []itemUOMRequest     `json:"uoms"`
}

func (h *ItemHandler) createItem(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	principal, wsID, ok := extractCaller(w, r, h.logger)
	if !ok {
		return
	}

	var req createItemRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}

	created, err := h.service.Create(r.Context(), principal, wsID, application.CreateItemInput{
		ID:                  req.ID,
		SKU:                 req.SKU,
		Barcode:             req.Barcode,
		QRToken:             req.QRToken,
		Name:                req.Name,
		PhotoMediaID:        req.PhotoMediaID,
		TemplateItemCode:    req.TemplateItemCode,
		ItemKind:            req.ItemKind,
		Category:            req.Category,
		CustomAttributes:    req.CustomAttributes,
		BaseUnit:            req.BaseUnit,
		PackSizeNote:        req.PackSizeNote,
		MinStock:            req.MinStock,
		ParLevel:            req.ParLevel,
		SafetyStockDays:     req.SafetyStockDays,
		OrderingCost:        req.OrderingCost,
		HoldingCostAnnual:   req.HoldingCostAnnual,
		PreferredSupplierID: req.PreferredSupplierID,
		DefaultLocationID:   req.DefaultLocationID,
		AssetStatus:         req.AssetStatus,
		MaintenanceNotes:    req.MaintenanceNotes,
		NextMaintenanceDate: req.NextMaintenanceDate,
		LastUnitCost:        req.LastUnitCost,
		LastSalePrice:       req.LastSalePrice,
		Currency:            req.Currency,
		Notes:               req.Notes,
		Status:              req.Status,
		UOMs:                toApplicationUOMs(req.UOMs),
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, created)
}

type updateItemRequest struct {
	ExpectedVersion     *int                              `json:"expectedVersion"`
	SKU                 jsonOptional[string]              `json:"sku"`
	Barcode             jsonOptional[string]              `json:"barcode"`
	QRToken             jsonOptional[string]              `json:"qrToken"`
	Name                jsonOptional[string]              `json:"name"`
	PhotoMediaID        jsonOptional[uuid.UUID]           `json:"photoMediaId"`
	TemplateItemCode    jsonOptional[string]              `json:"templateItemCode"`
	ItemKind            jsonOptional[domain.ItemKind]     `json:"itemKind"`
	Category            jsonOptional[string]              `json:"category"`
	CustomAttributes    jsonOptional[map[string]any]      `json:"customAttributes"`
	BaseUnit            jsonOptional[domain.BaseUnit]     `json:"baseUnit"`
	PackSizeNote        jsonOptional[string]              `json:"packSizeNote"`
	MinStock            jsonOptional[int]                 `json:"minStock"`
	ParLevel            jsonOptional[int]                 `json:"parLevel"`
	SafetyStockDays     jsonOptional[int]                 `json:"safetyStockDays"`
	OrderingCost        jsonOptional[string]              `json:"orderingCost"`
	HoldingCostAnnual   jsonOptional[string]              `json:"holdingCostAnnual"`
	PreferredSupplierID jsonOptional[uuid.UUID]           `json:"preferredSupplierId"`
	DefaultLocationID   jsonOptional[uuid.UUID]           `json:"defaultLocationId"`
	AssetStatus         jsonOptional[domain.AssetStatus]  `json:"assetStatus"`
	MaintenanceNotes    jsonOptional[string]              `json:"maintenanceNotes"`
	NextMaintenanceDate jsonOptional[string]              `json:"nextMaintenanceDate"`
	LastUnitCost        jsonOptional[string]              `json:"lastUnitCost"`
	LastSalePrice       jsonOptional[string]              `json:"lastSalePrice"`
	Currency            jsonOptional[string]              `json:"currency"`
	Notes               jsonOptional[string]              `json:"notes"`
	Status              jsonOptional[domain.RecordStatus] `json:"status"`
	UOMs                jsonOptional[[]itemUOMRequest]    `json:"uoms"`
}

func (h *ItemHandler) updateItem(w http.ResponseWriter, r *http.Request) {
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

	var req updateItemRequest
	if err := httputil.DecodeJSON(w, r, &req, 0); err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	if req.ExpectedVersion == nil || *req.ExpectedVersion < 1 {
		httputil.WriteError(w, r, http.StatusBadRequest, httputil.CodeValidationError, "expectedVersion is required and must be >= 1.", map[string]any{"field": "expectedVersion"})
		return
	}

	var uomsOpt domain.Optional[[]application.ItemUOMWriteInput]
	if req.UOMs.Set {
		uomsOpt.Set = true
		if req.UOMs.Value != nil {
			converted := toApplicationUOMs(*req.UOMs.Value)
			uomsOpt.Value = &converted
		}
	}

	updated, err := h.service.Update(r.Context(), principal, wsID, itemID, application.UpdateItemInput{
		ExpectedVersion:     *req.ExpectedVersion,
		SKU:                 req.SKU.toDomain(),
		Barcode:             req.Barcode.toDomain(),
		QRToken:             req.QRToken.toDomain(),
		Name:                req.Name.toDomain(),
		PhotoMediaID:        req.PhotoMediaID.toDomain(),
		TemplateItemCode:    req.TemplateItemCode.toDomain(),
		ItemKind:            req.ItemKind.toDomain(),
		Category:            req.Category.toDomain(),
		CustomAttributes:    req.CustomAttributes.toDomain(),
		BaseUnit:            req.BaseUnit.toDomain(),
		PackSizeNote:        req.PackSizeNote.toDomain(),
		MinStock:            req.MinStock.toDomain(),
		ParLevel:            req.ParLevel.toDomain(),
		SafetyStockDays:     req.SafetyStockDays.toDomain(),
		OrderingCost:        req.OrderingCost.toDomain(),
		HoldingCostAnnual:   req.HoldingCostAnnual.toDomain(),
		PreferredSupplierID: req.PreferredSupplierID.toDomain(),
		DefaultLocationID:   req.DefaultLocationID.toDomain(),
		AssetStatus:         req.AssetStatus.toDomain(),
		MaintenanceNotes:    req.MaintenanceNotes.toDomain(),
		NextMaintenanceDate: req.NextMaintenanceDate.toDomain(),
		LastUnitCost:        req.LastUnitCost.toDomain(),
		LastSalePrice:       req.LastSalePrice.toDomain(),
		Currency:            req.Currency.toDomain(),
		Notes:               req.Notes.toDomain(),
		Status:              req.Status.toDomain(),
		UOMs:                uomsOpt,
	})
	if err != nil {
		writeMappedError(w, r, h.logger, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}
