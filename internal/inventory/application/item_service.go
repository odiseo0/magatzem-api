package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// ListItemsInput configures workspace-scoped item catalog search and filtering.
type ListItemsInput struct {
	Query       string
	ItemKind    *domain.ItemKind
	Category    string
	Status      *domain.RecordStatus
	LocationID  *uuid.UUID
	AlertStatus *domain.ItemAlertStatus
	Page        int
	Limit       int
}

// ListItemsResult carries paginated catalog items with stock summaries.
type ListItemsResult struct {
	Items []domain.ItemSummary
	Total int
	Page  int
	Limit int
}

// ItemUOMWriteInput defines a Multi-UOM conversion input for item creation or update.
type ItemUOMWriteInput struct {
	ID           *uuid.UUID
	UOMCode      string
	UOMLabel     string
	FactorToBase int
	Barcode      *string
	UsageRole    domain.UOMUsageRole
}

// UpsertItemUOMInput holds parameters for idempotently creating or updating a single Multi-UOM conversion.
type UpsertItemUOMInput struct {
	ID              *uuid.UUID
	ExpectedVersion *int
	UOMCode         string
	UOMLabel        string
	FactorToBase    int
	Barcode         *string
	UsageRole       domain.UOMUsageRole
}

// CreateItemInput holds parameters for creating an item and its Multi-UOM conversions.
type CreateItemInput struct {
	ID                  *uuid.UUID
	SKU                 *string
	Barcode             *string
	QRToken             *string
	Name                string
	PhotoMediaID        *uuid.UUID
	TemplateItemCode    *string
	ItemKind            domain.ItemKind
	Category            string
	CustomAttributes    map[string]any
	BaseUnit            domain.BaseUnit
	PackSizeNote        *string
	MinStock            int
	ParLevel            int
	SafetyStockDays     int
	OrderingCost        *string
	HoldingCostAnnual   *string
	PreferredSupplierID *uuid.UUID
	DefaultLocationID   *uuid.UUID
	AssetStatus         *domain.AssetStatus
	MaintenanceNotes    *string
	NextMaintenanceDate *string
	LastUnitCost        *string
	LastSalePrice       *string
	Currency            *string
	Notes               *string
	Status              *domain.RecordStatus
	UOMs                []ItemUOMWriteInput
}

// UpdateItemInput holds optimistic-locking patch fields for an existing item.
type UpdateItemInput struct {
	ExpectedVersion     int
	SKU                 domain.Optional[string]
	Barcode             domain.Optional[string]
	QRToken             domain.Optional[string]
	Name                domain.Optional[string]
	PhotoMediaID        domain.Optional[uuid.UUID]
	TemplateItemCode    domain.Optional[string]
	ItemKind            domain.Optional[domain.ItemKind]
	Category            domain.Optional[string]
	CustomAttributes    domain.Optional[map[string]any]
	BaseUnit            domain.Optional[domain.BaseUnit]
	PackSizeNote        domain.Optional[string]
	MinStock            domain.Optional[int]
	ParLevel            domain.Optional[int]
	SafetyStockDays     domain.Optional[int]
	OrderingCost        domain.Optional[string]
	HoldingCostAnnual   domain.Optional[string]
	PreferredSupplierID domain.Optional[uuid.UUID]
	DefaultLocationID   domain.Optional[uuid.UUID]
	AssetStatus         domain.Optional[domain.AssetStatus]
	MaintenanceNotes    domain.Optional[string]
	NextMaintenanceDate domain.Optional[string]
	LastUnitCost        domain.Optional[string]
	LastSalePrice       domain.Optional[string]
	Currency            domain.Optional[string]
	Notes               domain.Optional[string]
	Status              domain.Optional[domain.RecordStatus]
	UOMs                domain.Optional[[]ItemUOMWriteInput]
}

// ItemService coordinates item catalog, Multi-UOM conversions, live RBAC, sync log, and audit writes.
type ItemService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	media      MediaValidator
	now        func() time.Time
}

// NewItemService constructs an ItemService.
func NewItemService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *ItemService {
	return &ItemService{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *ItemService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// WithMediaValidator injects an optional MediaValidator (typically backed by internal/media)
// so photoMediaId readiness checks run through the media component's public application interface.
func (s *ItemService) WithMediaValidator(mv MediaValidator) {
	s.media = mv
}

func (s *ItemService) ensureMediaReadyTx(ctx context.Context, tx db.DBTX, workspaceID, mediaID uuid.UUID) error {
	if s.media != nil {
		return s.media.EnsureReadyMediaWithPurposesTx(ctx, tx, workspaceID, mediaID, "item_photo")
	}
	ready, err := s.repo.CheckMediaReady(ctx, tx, workspaceID, mediaID, "item_photo")
	if err != nil {
		return fmt.Errorf("check photo media: %w", err)
	}
	if !ready {
		return domain.ErrMediaNotConfirmed
	}
	return nil
}

// List returns paginated catalog items matching in inside a repeatable-read snapshot.
func (s *ItemService) List(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in ListItemsInput,
) (ListItemsResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return ListItemsResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return ListItemsResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	cleanQuery, err := domain.SanitizeText(in.Query)
	if err != nil {
		return ListItemsResult{}, err
	}
	if len(cleanQuery) > domain.MaxNameBytes {
		return ListItemsResult{}, fmt.Errorf("%w: q exceeds maximum length of %d bytes", domain.ErrValidation, domain.MaxNameBytes)
	}
	cleanCategory, err := domain.SanitizeText(in.Category)
	if err != nil {
		return ListItemsResult{}, err
	}
	if len(cleanCategory) > domain.MaxCategoryBytes {
		return ListItemsResult{}, fmt.Errorf("%w: category exceeds maximum length of %d bytes", domain.ErrValidation, domain.MaxCategoryBytes)
	}
	if in.ItemKind != nil && !in.ItemKind.Valid() {
		return ListItemsResult{}, fmt.Errorf("%w: unsupported itemKind %q", domain.ErrValidation, *in.ItemKind)
	}
	if in.Status != nil && !in.Status.Valid() {
		return ListItemsResult{}, fmt.Errorf("%w: unsupported status %q", domain.ErrValidation, *in.Status)
	}
	if in.LocationID != nil && !domain.IsValidUUIDv7(*in.LocationID) {
		return ListItemsResult{}, fmt.Errorf("%w: locationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.AlertStatus != nil && !in.AlertStatus.Valid() {
		return ListItemsResult{}, fmt.Errorf("%w: unsupported alertStatus %q", domain.ErrValidation, *in.AlertStatus)
	}

	page, limit, offset, err := normalizePagination(in.Page, in.Limit)
	if err != nil {
		return ListItemsResult{}, err
	}

	filter := repository.ItemFilter{
		Query:       cleanQuery,
		ItemKind:    in.ItemKind,
		Category:    cleanCategory,
		Status:      in.Status,
		LocationID:  in.LocationID,
		AlertStatus: in.AlertStatus,
	}

	var result ListItemsResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		items, total, err := s.repo.ListItems(ctx, tx, workspaceID, filter, limit, offset)
		if err != nil {
			return fmt.Errorf("list items: %w", err)
		}
		result = ListItemsResult{
			Items: items,
			Total: total,
			Page:  page,
			Limit: limit,
		}
		return nil
	})
	if err != nil {
		return ListItemsResult{}, err
	}
	return result, nil
}

// Lookup resolves an active item by barcode (including item_uoms.barcode) or qrToken inside workspaceID.
func (s *ItemService) Lookup(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	barcode, qrToken string,
) (domain.ItemLookupResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.ItemLookupResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.ItemLookupResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	bc, err := domain.SanitizeText(barcode)
	if err != nil {
		return domain.ItemLookupResult{}, err
	}
	qr, err := domain.SanitizeText(qrToken)
	if err != nil {
		return domain.ItemLookupResult{}, err
	}
	if (bc == "" && qr == "") || (bc != "" && qr != "") {
		return domain.ItemLookupResult{}, fmt.Errorf("%w: provide exactly one of barcode or qrToken", domain.ErrValidation)
	}

	var res domain.ItemLookupResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		if qr != "" {
			item, err := s.repo.LookupItemByQRToken(ctx, tx, workspaceID, qr)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return domain.ErrNotFound
				}
				return fmt.Errorf("lookup item by qrToken: %w", err)
			}
			res = domain.ItemLookupResult{
				Item:         item,
				MatchedBy:    domain.ItemLookupMatchItemQRToken,
				FactorToBase: 1,
			}
			return nil
		}
		found, err := s.repo.LookupItemByBarcode(ctx, tx, workspaceID, bc)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lookup item by barcode: %w", err)
		}
		res = found
		return nil
	})
	if err != nil {
		return domain.ItemLookupResult{}, err
	}
	return res, nil
}

// GetDetail returns the full item card with balances, UOMs, batches (with ExpiryBand), and RFID tags.
func (s *ItemService) GetDetail(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
) (domain.ItemDetail, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.ItemDetail{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.ItemDetail{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(itemID) {
		return domain.ItemDetail{}, fmt.Errorf("%w: itemId must be a valid UUIDv7", domain.ErrValidation)
	}

	now := s.now().UTC()
	var detail domain.ItemDetail
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq)
		if err != nil {
			return err
		}
		localToday, err := domain.LocalToday(now, wsCtx.TimeZone)
		if err != nil {
			return err
		}
		item, err := s.repo.GetItemByID(ctx, tx, workspaceID, itemID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("get item: %w", err)
		}
		uoms, err := s.repo.ListItemUOMs(ctx, tx, workspaceID, itemID)
		if err != nil {
			return fmt.Errorf("list item uoms: %w", err)
		}
		balances, err := s.repo.ListItemStockBalances(ctx, tx, workspaceID, itemID)
		if err != nil {
			return fmt.Errorf("list item balances: %w", err)
		}
		batches, _, err := s.repo.ListItemBatches(ctx, tx, workspaceID, itemID, repository.BatchFilter{}, false, 0, 0)
		if err != nil {
			return fmt.Errorf("list item batches: %w", err)
		}
		tags, err := s.repo.ListItemRFIDTags(ctx, tx, workspaceID, itemID)
		if err != nil {
			return fmt.Errorf("list item rfid tags: %w", err)
		}

		totalQty := 0
		for _, b := range balances {
			totalQty += b.QtyOnHand
		}
		for i := range batches {
			expDate, parseErr := domain.ParseCivilDate(batches[i].ExpiresAt)
			if parseErr == nil {
				batches[i].ExpiryBand = domain.ClassifyExpiryBand(expDate, localToday)
			}
		}

		detail = domain.ItemDetail{
			Item:           item,
			TotalQtyOnHand: totalQty,
			AlertStatus:    domain.ComputeAlertStatus(totalQty, item.MinStock),
			UOMs:           uoms,
			StockBalances:  balances,
			Batches:        batches,
			RFIDTags:       tags,
		}
		return nil
	})
	if err != nil {
		return domain.ItemDetail{}, err
	}
	return detail, nil
}

// Create creates an item and its Multi-UOM conversions in a single transaction with live RBAC, sync log, and audit.
func (s *ItemService) Create(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateItemInput,
) (domain.ItemWithUOMs, error) {
	candidate, uomCandidates, actorUserID, integrationTokenID, err := s.prepareCreateItem(principal, workspaceID, in)
	if err != nil {
		return domain.ItemWithUOMs{}, err
	}

	now := s.now().UTC()
	var result domain.ItemWithUOMs
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execCreateItemTx(ctx, tx, principal, workspaceID, candidate, uomCandidates, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		result = saved
		return nil
	})
	if err != nil {
		return domain.ItemWithUOMs{}, err
	}
	return result, nil
}

// CreateTx creates an item and its Multi-UOM conversions inside a caller-supplied transaction
// and returns the maximum sync_change_log seq produced.
func (s *ItemService) CreateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateItemInput,
) (domain.ItemWithUOMs, int64, error) {
	if tx == nil {
		return domain.ItemWithUOMs{}, 0, errors.New("item transaction is nil")
	}
	candidate, uomCandidates, actorUserID, integrationTokenID, err := s.prepareCreateItem(principal, workspaceID, in)
	if err != nil {
		return domain.ItemWithUOMs{}, 0, err
	}
	return s.execCreateItemTx(ctx, tx, principal, workspaceID, candidate, uomCandidates, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *ItemService) prepareCreateItem(
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateItemInput,
) (domain.Item, []domain.ItemUOM, *uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Item{}, nil, nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Item{}, nil, nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.Item{}, nil, nil, nil, err
	}

	var itemID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.Item{}, nil, nil, nil, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		itemID = *in.ID
	} else {
		itemID, err = uuid.NewV7()
		if err != nil {
			return domain.Item{}, nil, nil, nil, fmt.Errorf("generate item id: %w", err)
		}
	}

	status := domain.StatusActive
	if in.Status != nil {
		status = *in.Status
	}

	var qrToken string
	if in.QRToken != nil {
		qrToken = *in.QRToken
	} else {
		qrToken, err = domain.GenerateItemQRToken()
		if err != nil {
			return domain.Item{}, nil, nil, nil, err
		}
	}

	candidate := domain.Item{
		ID:                  itemID,
		WorkspaceID:         workspaceID,
		SKU:                 in.SKU,
		Barcode:             in.Barcode,
		QRToken:             qrToken,
		Name:                in.Name,
		PhotoMediaID:        in.PhotoMediaID,
		TemplateItemCode:    in.TemplateItemCode,
		ItemKind:            in.ItemKind,
		Category:            in.Category,
		CustomAttributes:    in.CustomAttributes,
		BaseUnit:            in.BaseUnit,
		PackSizeNote:        in.PackSizeNote,
		MinStock:            in.MinStock,
		ParLevel:            in.ParLevel,
		SafetyStockDays:     in.SafetyStockDays,
		OrderingCost:        in.OrderingCost,
		HoldingCostAnnual:   in.HoldingCostAnnual,
		PreferredSupplierID: in.PreferredSupplierID,
		DefaultLocationID:   in.DefaultLocationID,
		AssetStatus:         in.AssetStatus,
		MaintenanceNotes:    in.MaintenanceNotes,
		NextMaintenanceDate: in.NextMaintenanceDate,
		LastUnitCost:        in.LastUnitCost,
		LastSalePrice:       in.LastSalePrice,
		Currency:            in.Currency,
		Notes:               in.Notes,
		Status:              status,
	}
	if err := domain.ValidateItem(&candidate); err != nil {
		return domain.Item{}, nil, nil, nil, err
	}

	uomCandidates, err := buildAndValidateUOMs(workspaceID, itemID, in.UOMs)
	if err != nil {
		return domain.Item{}, nil, nil, nil, err
	}
	return candidate, uomCandidates, actorUserID, integrationTokenID, nil
}

func (s *ItemService) execCreateItemTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	candidate domain.Item,
	uomCandidates []domain.ItemUOM,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.ItemWithUOMs, int64, error) {
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.ItemWithUOMs{}, 0, err
	}

	if candidate.PhotoMediaID != nil {
		if err := s.ensureMediaReadyTx(ctx, tx, workspaceID, *candidate.PhotoMediaID); err != nil {
			return domain.ItemWithUOMs{}, 0, err
		}
	}

	savedItem, err := s.repo.InsertItem(ctx, tx, candidate, now)
	if err != nil {
		return domain.ItemWithUOMs{}, 0, err
	}

	savedUOMs := make([]domain.ItemUOM, 0, len(uomCandidates))
	for _, uc := range uomCandidates {
		savedUOM, err := s.repo.InsertItemUOM(ctx, tx, uc, now)
		if err != nil {
			return domain.ItemWithUOMs{}, 0, err
		}
		savedUOMs = append(savedUOMs, savedUOM)
	}

	maxSeq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "item", savedItem.ID, "upsert", savedItem, now)
	if err != nil {
		return domain.ItemWithUOMs{}, 0, fmt.Errorf("append item sync change: %w", err)
	}
	for _, u := range savedUOMs {
		seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "item_uom", u.ID, "upsert", u, now)
		if err != nil {
			return domain.ItemWithUOMs{}, 0, fmt.Errorf("append item_uom sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}

	entityID := savedItem.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "item.created",
		EntityType:         "item",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"name":     savedItem.Name,
			"itemKind": string(savedItem.ItemKind),
			"uomCount": len(savedUOMs),
			"version":  savedItem.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.ItemWithUOMs{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return domain.ItemWithUOMs{
		Item: savedItem,
		UOMs: savedUOMs,
	}, maxSeq, nil
}

// Update modifies an item (and optionally reconciles its Multi-UOM conversions) with expectedVersion check.
func (s *ItemService) Update(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpdateItemInput,
) (domain.ItemWithUOMs, error) {
	uomCandidates, actorUserID, integrationTokenID, err := s.prepareUpdateItem(principal, workspaceID, itemID, in)
	if err != nil {
		return domain.ItemWithUOMs{}, err
	}

	now := s.now().UTC()
	var result domain.ItemWithUOMs
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execUpdateItemTx(ctx, tx, principal, workspaceID, itemID, in, uomCandidates, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		result = saved
		return nil
	})
	if err != nil {
		return domain.ItemWithUOMs{}, err
	}
	return result, nil
}

// UpdateTx modifies an item inside a caller-supplied transaction and returns the maximum sync_change_log seq.
func (s *ItemService) UpdateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpdateItemInput,
) (domain.ItemWithUOMs, int64, error) {
	if tx == nil {
		return domain.ItemWithUOMs{}, 0, errors.New("item transaction is nil")
	}
	uomCandidates, actorUserID, integrationTokenID, err := s.prepareUpdateItem(principal, workspaceID, itemID, in)
	if err != nil {
		return domain.ItemWithUOMs{}, 0, err
	}
	return s.execUpdateItemTx(ctx, tx, principal, workspaceID, itemID, in, uomCandidates, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *ItemService) prepareUpdateItem(
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpdateItemInput,
) ([]domain.ItemUOM, *uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return nil, nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(itemID) {
		return nil, nil, nil, fmt.Errorf("%w: itemId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return nil, nil, nil, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	if !hasItemPatchField(in) {
		return nil, nil, nil, fmt.Errorf("%w: at least one field must be provided for update", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := validateRequiredItemPatchFields(in); err != nil {
		return nil, nil, nil, err
	}

	var uomCandidates []domain.ItemUOM
	if in.UOMs.Set {
		uomCandidates, err = buildAndValidateUOMs(workspaceID, itemID, *in.UOMs.Value)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return uomCandidates, actorUserID, integrationTokenID, nil
}

func (s *ItemService) execUpdateItemTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpdateItemInput,
	uomCandidates []domain.ItemUOM,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.ItemWithUOMs, int64, error) {
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.ItemWithUOMs{}, 0, err
	}

	current, err := s.repo.GetItemForUpdate(ctx, tx, workspaceID, itemID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ItemWithUOMs{}, 0, domain.ErrNotFound
		}
		return domain.ItemWithUOMs{}, 0, fmt.Errorf("lock item: %w", err)
	}
	if current.Version != in.ExpectedVersion {
		return domain.ItemWithUOMs{}, 0, domain.ErrVersionConflict
	}

	if in.ItemKind.Set && in.ItemKind.Value != nil && *in.ItemKind.Value != current.ItemKind {
		hasHistory, err := s.repo.HasItemBatchesOrMovements(ctx, tx, workspaceID, itemID)
		if err != nil {
			return domain.ItemWithUOMs{}, 0, fmt.Errorf("check item history: %w", err)
		}
		if hasHistory {
			return domain.ItemWithUOMs{}, 0, &domain.RuleError{
				Field:         "itemKind",
				Message:       "Cannot change itemKind after batches or movements have been recorded.",
				Unprocessable: true,
			}
		}
	}

	if in.PhotoMediaID.Set && in.PhotoMediaID.Value != nil && (current.PhotoMediaID == nil || *current.PhotoMediaID != *in.PhotoMediaID.Value) {
		if err := s.ensureMediaReadyTx(ctx, tx, workspaceID, *in.PhotoMediaID.Value); err != nil {
			return domain.ItemWithUOMs{}, 0, err
		}
	}

	merged := applyItemPatch(current, in)
	if err := domain.ValidateItem(&merged); err != nil {
		return domain.ItemWithUOMs{}, 0, err
	}

	savedItem, err := s.repo.UpdateItem(ctx, tx, merged, now)
	if err != nil {
		return domain.ItemWithUOMs{}, 0, err
	}

	var finalUOMs []domain.ItemUOM
	var deletedUOMs []domain.ItemUOM
	if in.UOMs.Set {
		finalUOMs, deletedUOMs, err = s.reconcileItemUOMs(ctx, tx, workspaceID, itemID, *in.UOMs.Value, uomCandidates, now)
		if err != nil {
			return domain.ItemWithUOMs{}, 0, err
		}
	} else {
		finalUOMs, err = s.repo.ListItemUOMs(ctx, tx, workspaceID, itemID)
		if err != nil {
			return domain.ItemWithUOMs{}, 0, fmt.Errorf("list item uoms: %w", err)
		}
	}

	// Emit sync_change_log entries after all row locks and DB writes so mag_sync_log is acquired last
	// without risk of lock-order inversion, keeping parent item changes ahead of child UOM changes.
	maxSeq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "item", savedItem.ID, "upsert", savedItem, now)
	if err != nil {
		return domain.ItemWithUOMs{}, 0, fmt.Errorf("append item sync change: %w", err)
	}
	for _, del := range deletedUOMs {
		delPayload := map[string]any{
			"id":          del.ID,
			"workspaceId": workspaceID,
			"itemId":      itemID,
		}
		seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "item_uom", del.ID, "delete", delPayload, now)
		if err != nil {
			return domain.ItemWithUOMs{}, 0, fmt.Errorf("append item_uom delete sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	for _, u := range finalUOMs {
		if !in.UOMs.Set {
			break
		}
		seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "item_uom", u.ID, "upsert", u, now)
		if err != nil {
			return domain.ItemWithUOMs{}, 0, fmt.Errorf("append item_uom upsert sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}

	entityID := savedItem.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "item.updated",
		EntityType:         "item",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"name":     savedItem.Name,
			"status":   string(savedItem.Status),
			"uomCount": len(finalUOMs),
			"version":  savedItem.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.ItemWithUOMs{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return domain.ItemWithUOMs{
		Item: savedItem,
		UOMs: finalUOMs,
	}, maxSeq, nil
}

// UpsertItemUOM creates or updates a single Multi-UOM conversion inside a single transaction.
func (s *ItemService) UpsertItemUOM(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpsertItemUOMInput,
) (domain.ItemUOM, error) {
	actorUserID, integrationTokenID, err := s.prepareUpsertItemUOM(principal, workspaceID, itemID, in)
	if err != nil {
		return domain.ItemUOM{}, err
	}

	now := s.now().UTC()
	var saved domain.ItemUOM
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		out, _, err := s.execUpsertItemUOMTx(ctx, tx, principal, workspaceID, itemID, in, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		saved = out
		return nil
	})
	if err != nil {
		return domain.ItemUOM{}, err
	}
	return saved, nil
}

// UpsertItemUOMTx creates or updates a single Multi-UOM conversion inside a caller-supplied transaction.
func (s *ItemService) UpsertItemUOMTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpsertItemUOMInput,
) (domain.ItemUOM, int64, error) {
	if tx == nil {
		return domain.ItemUOM{}, 0, errors.New("item transaction is nil")
	}
	actorUserID, integrationTokenID, err := s.prepareUpsertItemUOM(principal, workspaceID, itemID, in)
	if err != nil {
		return domain.ItemUOM{}, 0, err
	}
	return s.execUpsertItemUOMTx(ctx, tx, principal, workspaceID, itemID, in, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *ItemService) prepareUpsertItemUOM(
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpsertItemUOMInput,
) (*uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(itemID) {
		return nil, nil, fmt.Errorf("%w: itemId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ID != nil && !domain.IsValidUUIDv7(*in.ID) {
		return nil, nil, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion != nil && *in.ExpectedVersion < 1 {
		return nil, nil, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	placeholderID := itemID
	if in.ID != nil {
		placeholderID = *in.ID
	}
	probe := domain.ItemUOM{
		ID:           placeholderID,
		WorkspaceID:  workspaceID,
		ItemID:       itemID,
		UOMCode:      in.UOMCode,
		UOMLabel:     in.UOMLabel,
		FactorToBase: in.FactorToBase,
		Barcode:      in.Barcode,
		UsageRole:    in.UsageRole,
	}
	if err := domain.ValidateItemUOMRecord(&probe); err != nil {
		return nil, nil, err
	}
	return actorUserID, integrationTokenID, nil
}

func (s *ItemService) execUpsertItemUOMTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in UpsertItemUOMInput,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.ItemUOM, int64, error) {
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.ItemUOM{}, 0, err
	}

	if _, err := s.repo.GetItemForUpdate(ctx, tx, workspaceID, itemID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ItemUOM{}, 0, domain.ErrNotFound
		}
		return domain.ItemUOM{}, 0, fmt.Errorf("lock item: %w", err)
	}

	existing, err := s.repo.ListItemUOMsForUpdate(ctx, tx, workspaceID, itemID)
	if err != nil {
		return domain.ItemUOM{}, 0, fmt.Errorf("lock item uoms: %w", err)
	}

	var matched *domain.ItemUOM
	if in.ID != nil {
		for i := range existing {
			if existing[i].ID == *in.ID {
				ex := existing[i]
				matched = &ex
				break
			}
		}
	} else {
		codeKey := strings.ToLower(strings.TrimSpace(in.UOMCode))
		for i := range existing {
			if strings.ToLower(strings.TrimSpace(existing[i].UOMCode)) == codeKey {
				ex := existing[i]
				matched = &ex
				break
			}
		}
	}

	if matched != nil {
		if in.ExpectedVersion != nil && matched.Version != *in.ExpectedVersion {
			return domain.ItemUOM{}, 0, domain.ErrVersionConflict
		}
	} else if in.ExpectedVersion != nil {
		return domain.ItemUOM{}, 0, domain.ErrVersionConflict
	}

	var uomID uuid.UUID
	switch {
	case matched != nil:
		uomID = matched.ID
	case in.ID != nil:
		uomID = *in.ID
	default:
		uomID, err = uuid.NewV7()
		if err != nil {
			return domain.ItemUOM{}, 0, fmt.Errorf("generate uom id: %w", err)
		}
	}

	if matched == nil && len(existing) >= domain.MaxItemUOMsPerItem {
		return domain.ItemUOM{}, 0, fmt.Errorf("%w: uoms cannot exceed %d entries per item", domain.ErrValidation, domain.MaxItemUOMsPerItem)
	}

	candidate := domain.ItemUOM{
		ID:           uomID,
		WorkspaceID:  workspaceID,
		ItemID:       itemID,
		UOMCode:      in.UOMCode,
		UOMLabel:     in.UOMLabel,
		FactorToBase: in.FactorToBase,
		Barcode:      in.Barcode,
		UsageRole:    in.UsageRole,
	}
	if err := domain.ValidateItemUOMRecord(&candidate); err != nil {
		return domain.ItemUOM{}, 0, err
	}
	for _, ex := range existing {
		if ex.ID != uomID && strings.EqualFold(strings.TrimSpace(ex.UOMCode), candidate.UOMCode) {
			return domain.ItemUOM{}, 0, &domain.RuleError{
				Field:         "uoms.uomCode",
				Message:       "Duplicate uomCode for this item.",
				Unprocessable: true,
			}
		}
	}

	var saved domain.ItemUOM
	if matched != nil {
		saved, err = s.repo.UpdateItemUOM(ctx, tx, candidate, now)
	} else {
		saved, err = s.repo.InsertItemUOM(ctx, tx, candidate, now)
	}
	if err != nil {
		return domain.ItemUOM{}, 0, err
	}

	seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "item_uom", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.ItemUOM{}, 0, fmt.Errorf("append item_uom sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "item_uom.upserted",
		EntityType:         "item_uom",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"itemId":       itemID.String(),
			"uomCode":      saved.UOMCode,
			"factorToBase": saved.FactorToBase,
			"version":      saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.ItemUOM{}, 0, fmt.Errorf("record audit event: %w", err)
	}
	return saved, seq, nil
}

func (s *ItemService) reconcileItemUOMs(
	ctx context.Context,
	tx db.DBTX,
	workspaceID, itemID uuid.UUID,
	rawInputs []ItemUOMWriteInput,
	candidates []domain.ItemUOM,
	now time.Time,
) ([]domain.ItemUOM, []domain.ItemUOM, error) {
	existing, err := s.repo.ListItemUOMsForUpdate(ctx, tx, workspaceID, itemID)
	if err != nil {
		return nil, nil, fmt.Errorf("lock item uoms: %w", err)
	}

	existingByID := make(map[uuid.UUID]domain.ItemUOM, len(existing))
	existingByCode := make(map[string]domain.ItemUOM, len(existing))
	for _, ex := range existing {
		existingByID[ex.ID] = ex
		existingByCode[strings.ToLower(strings.TrimSpace(ex.UOMCode))] = ex
	}

	matchedTargetForIdx := make([]*domain.ItemUOM, len(candidates))
	usedExistingIDs := make(map[uuid.UUID]bool, len(existing))

	// First pass: match explicit IDs.
	for i := range candidates {
		if rawInputs[i].ID == nil {
			continue
		}
		ex, ok := existingByID[candidates[i].ID]
		if ok {
			exCopy := ex
			matchedTargetForIdx[i] = &exCopy
			usedExistingIDs[ex.ID] = true
		}
	}

	// Second pass: match remaining inputs by normalized uomCode.
	for i := range candidates {
		if matchedTargetForIdx[i] != nil || rawInputs[i].ID != nil {
			continue
		}
		codeKey := strings.ToLower(strings.TrimSpace(candidates[i].UOMCode))
		if ex, ok := existingByCode[codeKey]; ok && !usedExistingIDs[ex.ID] {
			exCopy := ex
			matchedTargetForIdx[i] = &exCopy
			candidates[i].ID = ex.ID
			usedExistingIDs[ex.ID] = true
		}
	}

	var deletedUOMs []domain.ItemUOM
	// Delete removed UOMs first so freed codes/barcodes can be reused cleanly.
	for _, ex := range existing {
		if usedExistingIDs[ex.ID] {
			continue
		}
		if err := s.repo.DeleteItemUOM(ctx, tx, workspaceID, ex.ID); err != nil {
			return nil, nil, err
		}
		deletedUOMs = append(deletedUOMs, ex)
	}

	// Clear colliding unique keys among matched existing UOMs so code/barcode swaps succeed cleanly.
	oldCodes := make(map[string]uuid.UUID, len(existing))
	oldBarcodes := make(map[string]uuid.UUID, len(existing))
	for _, ex := range existing {
		if !usedExistingIDs[ex.ID] {
			continue
		}
		oldCodes[strings.ToLower(strings.TrimSpace(ex.UOMCode))] = ex.ID
		if ex.Barcode != nil {
			oldBarcodes[*ex.Barcode] = ex.ID
		}
	}
	cleared := make(map[uuid.UUID]bool)
	for _, c := range candidates {
		if ownerID, ok := oldCodes[strings.ToLower(c.UOMCode)]; ok && ownerID != c.ID && !cleared[ownerID] {
			if err := s.repo.ClearItemUOMUniqueKeys(ctx, tx, workspaceID, ownerID); err != nil {
				return nil, nil, fmt.Errorf("clear colliding uom keys: %w", err)
			}
			cleared[ownerID] = true
		}
		if c.Barcode != nil {
			if ownerID, ok := oldBarcodes[*c.Barcode]; ok && ownerID != c.ID && !cleared[ownerID] {
				if err := s.repo.ClearItemUOMUniqueKeys(ctx, tx, workspaceID, ownerID); err != nil {
					return nil, nil, fmt.Errorf("clear colliding uom keys: %w", err)
				}
				cleared[ownerID] = true
			}
		}
	}

	finalUOMs := make([]domain.ItemUOM, 0, len(candidates))
	for i, c := range candidates {
		var saved domain.ItemUOM
		if matchedTargetForIdx[i] != nil {
			saved, err = s.repo.UpdateItemUOM(ctx, tx, c, now)
		} else {
			saved, err = s.repo.InsertItemUOM(ctx, tx, c, now)
		}
		if err != nil {
			return nil, nil, err
		}
		finalUOMs = append(finalUOMs, saved)
	}
	return finalUOMs, deletedUOMs, nil
}

func buildAndValidateUOMs(workspaceID, itemID uuid.UUID, inputs []ItemUOMWriteInput) ([]domain.ItemUOM, error) {
	if len(inputs) > domain.MaxItemUOMsPerItem {
		return nil, fmt.Errorf("%w: uoms cannot exceed %d entries per item", domain.ErrValidation, domain.MaxItemUOMsPerItem)
	}
	seenIDs := make(map[uuid.UUID]struct{}, len(inputs))
	seenCodes := make(map[string]struct{}, len(inputs))
	seenBarcodes := make(map[string]struct{}, len(inputs))
	out := make([]domain.ItemUOM, 0, len(inputs))

	for _, in := range inputs {
		var uomID uuid.UUID
		if in.ID != nil {
			if !domain.IsValidUUIDv7(*in.ID) {
				return nil, fmt.Errorf("%w: uom id must be a valid UUIDv7", domain.ErrValidation)
			}
			if _, dup := seenIDs[*in.ID]; dup {
				return nil, &domain.RuleError{Field: "uoms.id", Message: "Duplicate id in uoms list.", Unprocessable: true}
			}
			seenIDs[*in.ID] = struct{}{}
			uomID = *in.ID
		} else {
			var err error
			uomID, err = uuid.NewV7()
			if err != nil {
				return nil, fmt.Errorf("generate uom id: %w", err)
			}
		}

		u := domain.ItemUOM{
			ID:           uomID,
			WorkspaceID:  workspaceID,
			ItemID:       itemID,
			UOMCode:      in.UOMCode,
			UOMLabel:     in.UOMLabel,
			FactorToBase: in.FactorToBase,
			Barcode:      in.Barcode,
			UsageRole:    in.UsageRole,
		}
		if err := domain.ValidateItemUOMRecord(&u); err != nil {
			return nil, err
		}

		codeKey := strings.ToLower(u.UOMCode)
		if _, dup := seenCodes[codeKey]; dup {
			return nil, &domain.RuleError{Field: "uoms.uomCode", Message: "Duplicate uomCode in uoms list.", Unprocessable: true}
		}
		seenCodes[codeKey] = struct{}{}

		if u.Barcode != nil {
			if _, dup := seenBarcodes[*u.Barcode]; dup {
				return nil, &domain.RuleError{Field: "uoms.barcode", Message: "Duplicate barcode in uoms list.", Unprocessable: true}
			}
			seenBarcodes[*u.Barcode] = struct{}{}
		}
		out = append(out, u)
	}
	return out, nil
}

func hasItemPatchField(in UpdateItemInput) bool {
	return in.SKU.Set ||
		in.Barcode.Set ||
		in.QRToken.Set ||
		in.Name.Set ||
		in.PhotoMediaID.Set ||
		in.TemplateItemCode.Set ||
		in.ItemKind.Set ||
		in.Category.Set ||
		in.CustomAttributes.Set ||
		in.BaseUnit.Set ||
		in.PackSizeNote.Set ||
		in.MinStock.Set ||
		in.ParLevel.Set ||
		in.SafetyStockDays.Set ||
		in.OrderingCost.Set ||
		in.HoldingCostAnnual.Set ||
		in.PreferredSupplierID.Set ||
		in.DefaultLocationID.Set ||
		in.AssetStatus.Set ||
		in.MaintenanceNotes.Set ||
		in.NextMaintenanceDate.Set ||
		in.LastUnitCost.Set ||
		in.LastSalePrice.Set ||
		in.Currency.Set ||
		in.Notes.Set ||
		in.Status.Set ||
		in.UOMs.Set
}

func validateRequiredItemPatchFields(in UpdateItemInput) error {
	if in.Name.Set && in.Name.Value == nil {
		return fmt.Errorf("%w: name cannot be null", domain.ErrValidation)
	}
	if in.Category.Set && in.Category.Value == nil {
		return fmt.Errorf("%w: category cannot be null", domain.ErrValidation)
	}
	if in.QRToken.Set && in.QRToken.Value == nil {
		return fmt.Errorf("%w: qrToken cannot be null", domain.ErrValidation)
	}
	if in.ItemKind.Set && in.ItemKind.Value == nil {
		return fmt.Errorf("%w: itemKind cannot be null", domain.ErrValidation)
	}
	if in.BaseUnit.Set && in.BaseUnit.Value == nil {
		return fmt.Errorf("%w: baseUnit cannot be null", domain.ErrValidation)
	}
	if in.CustomAttributes.Set && in.CustomAttributes.Value == nil {
		return fmt.Errorf("%w: customAttributes cannot be null", domain.ErrValidation)
	}
	if in.MinStock.Set && in.MinStock.Value == nil {
		return fmt.Errorf("%w: minStock cannot be null", domain.ErrValidation)
	}
	if in.ParLevel.Set && in.ParLevel.Value == nil {
		return fmt.Errorf("%w: parLevel cannot be null", domain.ErrValidation)
	}
	if in.SafetyStockDays.Set && in.SafetyStockDays.Value == nil {
		return fmt.Errorf("%w: safetyStockDays cannot be null", domain.ErrValidation)
	}
	if in.Status.Set && in.Status.Value == nil {
		return fmt.Errorf("%w: status cannot be null", domain.ErrValidation)
	}
	if in.UOMs.Set && in.UOMs.Value == nil {
		return fmt.Errorf("%w: uoms cannot be null; pass [] to clear", domain.ErrValidation)
	}
	return nil
}

func applyItemPatch(cur domain.Item, in UpdateItemInput) domain.Item {
	next := cur
	if in.SKU.Set {
		next.SKU = in.SKU.Value
	}
	if in.Barcode.Set {
		next.Barcode = in.Barcode.Value
	}
	if in.QRToken.Set && in.QRToken.Value != nil {
		next.QRToken = *in.QRToken.Value
	}
	if in.Name.Set && in.Name.Value != nil {
		next.Name = *in.Name.Value
	}
	if in.PhotoMediaID.Set {
		next.PhotoMediaID = in.PhotoMediaID.Value
	}
	if in.TemplateItemCode.Set {
		next.TemplateItemCode = in.TemplateItemCode.Value
	}
	if in.ItemKind.Set && in.ItemKind.Value != nil {
		next.ItemKind = *in.ItemKind.Value
	}
	if in.Category.Set && in.Category.Value != nil {
		next.Category = *in.Category.Value
	}
	if in.CustomAttributes.Set && in.CustomAttributes.Value != nil {
		next.CustomAttributes = *in.CustomAttributes.Value
	}
	if in.BaseUnit.Set && in.BaseUnit.Value != nil {
		next.BaseUnit = *in.BaseUnit.Value
	}
	if in.PackSizeNote.Set {
		next.PackSizeNote = in.PackSizeNote.Value
	}
	if in.MinStock.Set && in.MinStock.Value != nil {
		next.MinStock = *in.MinStock.Value
	}
	if in.ParLevel.Set && in.ParLevel.Value != nil {
		next.ParLevel = *in.ParLevel.Value
	}
	if in.SafetyStockDays.Set && in.SafetyStockDays.Value != nil {
		next.SafetyStockDays = *in.SafetyStockDays.Value
	}
	if in.OrderingCost.Set {
		next.OrderingCost = in.OrderingCost.Value
	}
	if in.HoldingCostAnnual.Set {
		next.HoldingCostAnnual = in.HoldingCostAnnual.Value
	}
	if in.PreferredSupplierID.Set {
		next.PreferredSupplierID = in.PreferredSupplierID.Value
	}
	if in.DefaultLocationID.Set {
		next.DefaultLocationID = in.DefaultLocationID.Value
	}
	if in.AssetStatus.Set {
		next.AssetStatus = in.AssetStatus.Value
	}
	if in.MaintenanceNotes.Set {
		next.MaintenanceNotes = in.MaintenanceNotes.Value
	}
	if in.NextMaintenanceDate.Set {
		next.NextMaintenanceDate = in.NextMaintenanceDate.Value
	}
	if in.LastUnitCost.Set {
		next.LastUnitCost = in.LastUnitCost.Value
	}
	if in.LastSalePrice.Set {
		next.LastSalePrice = in.LastSalePrice.Value
	}
	if in.Currency.Set {
		next.Currency = in.Currency.Value
	}
	if in.Notes.Set {
		next.Notes = in.Notes.Value
	}
	if in.Status.Set && in.Status.Value != nil {
		next.Status = *in.Status.Value
	}
	return next
}
