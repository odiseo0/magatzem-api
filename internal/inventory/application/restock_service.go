package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// RestockOrderItemInput defines a line item in a create/update restock order request.
type RestockOrderItemInput struct {
	ID                    *uuid.UUID
	ItemID                uuid.UUID
	DestinationLocationID *uuid.UUID
	RequestedQty          int
	UnitCost              *string
	Currency              *string
	BatchCode             *string
	ExpiresAt             *string
}

// CreateRestockOrderInput holds parameters for creating a draft restock order.
type CreateRestockOrderInput struct {
	ID             *uuid.UUID
	SupplierID     *uuid.UUID
	BlindReceiving *bool
	Notes          *string
	Items          []RestockOrderItemInput
}

// UpdateRestockOrderInput holds optimistic-locking update fields for a restock order.
type UpdateRestockOrderInput struct {
	ExpectedVersion int
	SupplierID      domain.Optional[uuid.UUID]
	BlindReceiving  *bool
	Notes           domain.Optional[string]
	Status          *domain.RestockOrderStatus
	Items           []RestockOrderItemInput
	HasItems        bool
}

// ListRestockOrdersInput configures paginated restock order listing.
type ListRestockOrdersInput struct {
	Status     *domain.RestockOrderStatus
	SupplierID *uuid.UUID
	Page       int
	Limit      int
}

// ListRestockOrdersResult carries paginated restock orders with their lines.
type ListRestockOrdersResult struct {
	Items []domain.RestockOrderWithItems `json:"items"`
	Total int                            `json:"total"`
	Page  int                            `json:"page"`
	Limit int                            `json:"limit"`
}

// ReceiveRestockLineInput describes counted physical units for one order line during receiving.
type ReceiveRestockLineInput struct {
	OrderItemID           *uuid.UUID
	ItemID                *uuid.UUID
	DestinationLocationID *uuid.UUID
	CountedQty            *int
	ReceivedQty           *int
	CaptureMethod         domain.CaptureMethod
	UnitCost              *string
	Currency              *string
	BatchCode             *string
	ExpiresAt             *string
	OperationID           *uuid.UUID
}

// ReceiveRestockOrderInput holds physical/blind receiving submission parameters.
type ReceiveRestockOrderInput struct {
	ExpectedVersion *int
	Lines           []ReceiveRestockLineInput
	OperationID     *uuid.UUID
}

// RestockService coordinates supplier restock suggestions, order lifecycle, and blind receiving.
type RestockService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	movements  *MovementService
	incidents  *IncidentService
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewRestockService constructs a RestockService.
func NewRestockService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	movements *MovementService,
	incidents *IncidentService,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *RestockService {
	return &RestockService{
		pool:       pool,
		repo:       repo,
		movements:  movements,
		incidents:  incidents,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *RestockService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Suggestions returns active items at or below minStock grouped by preferredSupplierId.
func (s *RestockService) Suggestions(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) ([]domain.RestockSuggestionGroup, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	var out []domain.RestockSuggestionGroup
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		groups, err := s.repo.ListRestockSuggestions(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list restock suggestions: %w", err)
		}
		out = groups
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// List returns paginated restock orders and their items inside a repeatable-read snapshot.
func (s *RestockService) List(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in ListRestockOrdersInput,
) (ListRestockOrdersResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return ListRestockOrdersResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return ListRestockOrdersResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.Status != nil && !in.Status.Valid() {
		return ListRestockOrdersResult{}, fmt.Errorf("%w: unsupported restock order status %q", domain.ErrValidation, *in.Status)
	}
	if in.SupplierID != nil && !domain.IsValidUUIDv7(*in.SupplierID) {
		return ListRestockOrdersResult{}, fmt.Errorf("%w: supplierId must be a valid UUIDv7", domain.ErrValidation)
	}
	page, limit, offset, err := normalizePagination(in.Page, in.Limit)
	if err != nil {
		return ListRestockOrdersResult{}, err
	}

	filter := repository.RestockOrderFilter{
		Status:     in.Status,
		SupplierID: in.SupplierID,
	}
	var out ListRestockOrdersResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		items, total, err := s.repo.ListRestockOrders(ctx, tx, workspaceID, filter, limit, offset)
		if err != nil {
			return fmt.Errorf("list restock orders: %w", err)
		}
		out = ListRestockOrdersResult{
			Items: items,
			Total: total,
			Page:  page,
			Limit: limit,
		}
		return nil
	})
	if err != nil {
		return ListRestockOrdersResult{}, err
	}
	return out, nil
}

// Create creates a draft restock order and its line items in a single transaction (human-only).
func (s *RestockService) Create(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateRestockOrderInput,
) (domain.RestockOrderWithItems, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.RestockOrderWithItems{}, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, err
	}
	var out domain.RestockOrderWithItems
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		res, _, err := s.CreateTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return domain.RestockOrderWithItems{}, err
	}
	return out, nil
}

// CreateTx creates a draft restock order inside a caller-supplied transaction (human-only).
func (s *RestockService) CreateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateRestockOrderInput,
) (domain.RestockOrderWithItems, int64, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.RestockOrderWithItems{}, 0, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if tx == nil {
		return domain.RestockOrderWithItems{}, 0, errors.New("restock transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.SupplierID != nil && !domain.IsValidUUIDv7(*in.SupplierID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: supplierId must be a valid UUIDv7", domain.ErrValidation)
	}

	var orderID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		orderID = *in.ID
	} else {
		var err error
		orderID, err = uuid.NewV7()
		if err != nil {
			return domain.RestockOrderWithItems{}, 0, fmt.Errorf("generate restock order id: %w", err)
		}
	}

	cleanNotes, err := normalizeRestockNotes(in.Notes)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}

	blindReceiving := true
	if in.BlindReceiving != nil {
		blindReceiving = *in.BlindReceiving
	}

	itemModels, err := validateAndBuildRestockItems(workspaceID, orderID, in.Items)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}

	now := s.now().UTC()
	savedOrder, err := s.repo.InsertRestockOrder(ctx, tx, domain.RestockOrder{
		ID:              orderID,
		WorkspaceID:     workspaceID,
		SupplierID:      in.SupplierID,
		Status:          domain.RestockStatusDraft,
		BlindReceiving:  blindReceiving,
		Notes:           cleanNotes,
		CreatedByUserID: principal.UserID,
		CreatedAt:       now,
	})
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}

	savedItems := make([]domain.RestockOrderItem, 0, len(itemModels))
	for _, im := range itemModels {
		savedItem, err := s.repo.InsertRestockOrderItem(ctx, tx, im)
		if err != nil {
			return domain.RestockOrderWithItems{}, 0, err
		}
		savedItems = append(savedItems, savedItem)
	}

	maxSeq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "restock_order", savedOrder.ID, "upsert", savedOrder, now)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("append restock_order sync change: %w", err)
	}
	for _, it := range savedItems {
		seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "restock_order_item", it.ID, "upsert", it, now)
		if err != nil {
			return domain.RestockOrderWithItems{}, 0, fmt.Errorf("append restock_order_item sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}

	userID := principal.UserID
	entityID := savedOrder.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID: workspaceID,
		ActorUserID: &userID,
		EventType:   "restock_order.created",
		EntityType:  "restock_order",
		EntityID:    &entityID,
		Metadata: map[string]any{
			"itemCount":      len(savedItems),
			"blindReceiving": savedOrder.BlindReceiving,
			"version":        savedOrder.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return domain.RestockOrderWithItems{
		RestockOrder: savedOrder,
		Items:        savedItems,
	}, maxSeq, nil
}

// Update modifies a draft restock order (and optionally replaces its lines) with optimistic locking (human-only).
func (s *RestockService) Update(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
	in UpdateRestockOrderInput,
) (domain.RestockOrderWithItems, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.RestockOrderWithItems{}, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, err
	}
	var out domain.RestockOrderWithItems
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		res, _, err := s.UpdateTx(ctx, tx, principal, workspaceID, orderID, in)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return domain.RestockOrderWithItems{}, err
	}
	return out, nil
}

// UpdateTx modifies a restock order inside the caller's transaction (human-only).
func (s *RestockService) UpdateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
	in UpdateRestockOrderInput,
) (domain.RestockOrderWithItems, int64, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.RestockOrderWithItems{}, 0, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if tx == nil {
		return domain.RestockOrderWithItems{}, 0, errors.New("restock transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(orderID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: orderId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	if in.SupplierID.Set && in.SupplierID.Value != nil && !domain.IsValidUUIDv7(*in.SupplierID.Value) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: supplierId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.Status != nil && *in.Status != domain.RestockStatusDraft && *in.Status != domain.RestockStatusCancelled {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: status update only allows 'draft' or 'cancelled'", domain.ErrValidation)
	}
	if !in.SupplierID.Set && in.BlindReceiving == nil && !in.Notes.Set && in.Status == nil && !in.HasItems {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: at least one field must be provided for update", domain.ErrValidation)
	}

	var newNotes domain.Optional[string]
	if in.Notes.Set {
		newNotes.Set = true
		if in.Notes.Value != nil {
			clean, err := normalizeRestockNotes(in.Notes.Value)
			if err != nil {
				return domain.RestockOrderWithItems{}, 0, err
			}
			newNotes.Value = clean
		}
	}

	var replacementItems []domain.RestockOrderItem
	if in.HasItems {
		var err error
		replacementItems, err = validateAndBuildRestockItems(workspaceID, orderID, in.Items)
		if err != nil {
			return domain.RestockOrderWithItems{}, 0, err
		}
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}

	current, err := s.repo.GetRestockOrderForUpdate(ctx, tx, workspaceID, orderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.RestockOrderWithItems{}, 0, domain.ErrNotFound
		}
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("lock restock order: %w", err)
	}
	if current.Version != in.ExpectedVersion {
		return domain.RestockOrderWithItems{}, 0, domain.ErrVersionConflict
	}

	cancellingSent := in.Status != nil && *in.Status == domain.RestockStatusCancelled && current.Status == domain.RestockStatusSent
	if current.Status != domain.RestockStatusDraft && !cancellingSent {
		return domain.RestockOrderWithItems{}, 0, &domain.RuleError{
			Field:         "status",
			Message:       "Only draft restock orders can be modified (or sent orders cancelled).",
			Unprocessable: true,
		}
	}
	if cancellingSent && (in.SupplierID.Set || in.BlindReceiving != nil || in.HasItems) {
		return domain.RestockOrderWithItems{}, 0, &domain.RuleError{
			Field:         "status",
			Message:       "Cannot edit supplier, blindReceiving, or items on a sent order.",
			Unprocessable: true,
		}
	}

	existingItems, err := s.repo.ListRestockOrderItems(ctx, tx, workspaceID, orderID)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("list restock order items: %w", err)
	}

	merged := current
	if in.SupplierID.Set {
		merged.SupplierID = in.SupplierID.Value
	}
	if in.BlindReceiving != nil {
		merged.BlindReceiving = *in.BlindReceiving
	}
	if newNotes.Set {
		merged.Notes = newNotes.Value
	}
	if in.Status != nil {
		merged.Status = *in.Status
	}

	now := s.now().UTC()
	updatedOrder, err := s.repo.UpdateRestockOrder(ctx, tx, merged, now)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}

	finalItems := existingItems
	var deletedItems []domain.RestockOrderItem
	if in.HasItems {
		keptIDs := make(map[uuid.UUID]bool, len(replacementItems))
		for _, ri := range replacementItems {
			keptIDs[ri.ID] = true
		}
		for _, oldItem := range existingItems {
			if !keptIDs[oldItem.ID] {
				deletedItems = append(deletedItems, oldItem)
			}
		}
		if err := s.repo.DeleteRestockOrderItemsForOrder(ctx, tx, workspaceID, orderID); err != nil {
			return domain.RestockOrderWithItems{}, 0, fmt.Errorf("replace restock order items: %w", err)
		}
		finalItems = make([]domain.RestockOrderItem, 0, len(replacementItems))
		for _, ri := range replacementItems {
			savedItem, err := s.repo.InsertRestockOrderItem(ctx, tx, ri)
			if err != nil {
				return domain.RestockOrderWithItems{}, 0, err
			}
			finalItems = append(finalItems, savedItem)
		}
	}

	maxSeq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "restock_order", updatedOrder.ID, "upsert", updatedOrder, now)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("append restock_order sync change: %w", err)
	}
	for _, del := range deletedItems {
		seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "restock_order_item", del.ID, "delete", map[string]any{
			"id":          del.ID,
			"workspaceId": workspaceID,
			"orderId":     orderID,
		}, now)
		if err != nil {
			return domain.RestockOrderWithItems{}, 0, fmt.Errorf("append restock_order_item delete sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	if in.HasItems {
		for _, it := range finalItems {
			seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "restock_order_item", it.ID, "upsert", it, now)
			if err != nil {
				return domain.RestockOrderWithItems{}, 0, fmt.Errorf("append restock_order_item sync change: %w", err)
			}
			if seq > maxSeq {
				maxSeq = seq
			}
		}
	}

	userID := principal.UserID
	entityID := updatedOrder.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID: workspaceID,
		ActorUserID: &userID,
		EventType:   "restock_order.updated",
		EntityType:  "restock_order",
		EntityID:    &entityID,
		Metadata: map[string]any{
			"status":    string(updatedOrder.Status),
			"itemCount": len(finalItems),
			"version":   updatedOrder.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return domain.RestockOrderWithItems{
		RestockOrder: updatedOrder,
		Items:        finalItems,
	}, maxSeq, nil
}

// UpsertTx creates or updates a restock order inside a caller transaction (used by offline sync UpsertRestockOrder).
func (s *RestockService) UpsertTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
	expectedVersion *int,
	supplierID domain.Optional[uuid.UUID],
	blindReceiving *bool,
	notes domain.Optional[string],
	status *domain.RestockOrderStatus,
	items []RestockOrderItemInput,
	hasItems bool,
) (domain.RestockOrderWithItems, int64, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.RestockOrderWithItems{}, 0, wsdomain.ErrForbidden
	}
	if tx == nil {
		return domain.RestockOrderWithItems{}, 0, errors.New("restock transaction is nil")
	}
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if !domain.IsValidUUIDv7(orderID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: orderId must be a valid UUIDv7", domain.ErrValidation)
	}

	_, err := s.repo.GetRestockOrderForUpdate(ctx, tx, workspaceID, orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		if expectedVersion != nil {
			return domain.RestockOrderWithItems{}, 0, domain.ErrNotFound
		}
		if status != nil && *status != domain.RestockStatusDraft {
			return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: new restock orders can only be created in 'draft' status", domain.ErrValidation)
		}
		return s.CreateTx(ctx, tx, principal, workspaceID, CreateRestockOrderInput{
			ID:             &orderID,
			SupplierID:     supplierID.Value,
			BlindReceiving: blindReceiving,
			Notes:          notes.Value,
			Items:          items,
		})
	}
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("check restock order for upsert: %w", err)
	}
	if expectedVersion == nil || *expectedVersion < 1 {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: expectedVersion is required when updating an existing restock order", domain.ErrValidation)
	}
	return s.UpdateTx(ctx, tx, principal, workspaceID, orderID, UpdateRestockOrderInput{
		ExpectedVersion: *expectedVersion,
		SupplierID:      supplierID,
		BlindReceiving:  blindReceiving,
		Notes:           notes,
		Status:          status,
		Items:           items,
		HasItems:        hasItems,
	})
}

// Send transitions a draft restock order to sent and stamps orderedAt (human-only).
func (s *RestockService) Send(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
	expectedVersion *int,
) (domain.RestockOrderWithItems, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.RestockOrderWithItems{}, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, err
	}
	var out domain.RestockOrderWithItems
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		res, _, err := s.SendTx(ctx, tx, principal, workspaceID, orderID, expectedVersion)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return domain.RestockOrderWithItems{}, err
	}
	return out, nil
}

// SendTx transitions a draft restock order to sent inside the caller's transaction (human-only).
func (s *RestockService) SendTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
	expectedVersion *int,
) (domain.RestockOrderWithItems, int64, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.RestockOrderWithItems{}, 0, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}
	if tx == nil {
		return domain.RestockOrderWithItems{}, 0, errors.New("restock transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(orderID) {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: orderId must be a valid UUIDv7", domain.ErrValidation)
	}
	if expectedVersion != nil && *expectedVersion < 1 {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.RestockOrderWithItems{}, 0, err
	}

	current, err := s.repo.GetRestockOrderForUpdate(ctx, tx, workspaceID, orderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.RestockOrderWithItems{}, 0, domain.ErrNotFound
		}
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("lock restock order: %w", err)
	}
	if expectedVersion != nil && current.Version != *expectedVersion {
		return domain.RestockOrderWithItems{}, 0, domain.ErrVersionConflict
	}
	if current.Status != domain.RestockStatusDraft {
		return domain.RestockOrderWithItems{}, 0, &domain.RuleError{
			Field:         "status",
			Message:       "Only draft restock orders can be sent.",
			Unprocessable: true,
		}
	}

	items, err := s.repo.ListRestockOrderItems(ctx, tx, workspaceID, orderID)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("list restock order items: %w", err)
	}
	if len(items) == 0 {
		return domain.RestockOrderWithItems{}, 0, &domain.RuleError{
			Field:         "items",
			Message:       "Cannot send a restock order without items.",
			Unprocessable: true,
		}
	}

	now := s.now().UTC()
	sentOrder, err := s.repo.MarkRestockOrderSent(ctx, tx, workspaceID, orderID, now)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("mark restock order sent: %w", err)
	}

	seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "restock_order", sentOrder.ID, "upsert", sentOrder, now)
	if err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("append restock_order sync change: %w", err)
	}

	userID := principal.UserID
	entityID := sentOrder.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID: workspaceID,
		ActorUserID: &userID,
		EventType:   "restock_order.sent",
		EntityType:  "restock_order",
		EntityID:    &entityID,
		Metadata: map[string]any{
			"itemCount": len(items),
			"version":   sentOrder.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.RestockOrderWithItems{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return domain.RestockOrderWithItems{
		RestockOrder: sentOrder,
		Items:        items,
	}, seq, nil
}

// Receive records physical/blind receiving, posts Kardex purchase_in entries, and opens
// quantity_mismatch incidents when countedQty differs from requestedQty (human-only).
func (s *RestockService) Receive(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
	in ReceiveRestockOrderInput,
) (domain.ReceiveRestockOrderResult, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.ReceiveRestockOrderResult{}, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.ReceiveRestockOrderResult{}, err
	}
	if s.movements == nil || s.incidents == nil {
		return domain.ReceiveRestockOrderResult{}, errors.New("restock service is misconfigured: nil movement or incident service")
	}

	var out domain.ReceiveRestockOrderResult
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		res, _, err := s.ReceiveTx(ctx, tx, principal, workspaceID, orderID, in, true)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return domain.ReceiveRestockOrderResult{}, err
	}
	return out, nil
}

type restockReceiveReceiptPayload struct {
	OperationID uuid.UUID                        `json:"operationId"`
	Status      string                           `json:"status"`
	Cursor      *int64                           `json:"cursor,omitempty"`
	RequestHash string                           `json:"requestHash"`
	Result      domain.ReceiveRestockOrderResult `json:"result"`
}

// ComputeReceiveRestockOrderRequestHash computes a canonical SHA-256 digest of a restock receiving request
// so REST and offline sync replays detect mismatched parameters for the same operationId.
func ComputeReceiveRestockOrderRequestHash(orderID uuid.UUID, in ReceiveRestockOrderInput) (string, error) {
	type canonLine struct {
		OrderItemID           *uuid.UUID           `json:"orderItemId,omitempty"`
		ItemID                *uuid.UUID           `json:"itemId,omitempty"`
		DestinationLocationID *uuid.UUID           `json:"destinationLocationId,omitempty"`
		CountedQty            *int                 `json:"countedQty,omitempty"`
		ReceivedQty           *int                 `json:"receivedQty,omitempty"`
		CaptureMethod         domain.CaptureMethod `json:"captureMethod"`
		UnitCost              *string              `json:"unitCost,omitempty"`
		Currency              *string              `json:"currency,omitempty"`
		BatchCode             *string              `json:"batchCode,omitempty"`
		ExpiresAt             *string              `json:"expiresAt,omitempty"`
		OperationID           *uuid.UUID           `json:"operationId,omitempty"`
	}
	trimPtr := func(p *string) *string {
		if p == nil {
			return nil
		}
		s := strings.TrimSpace(*p)
		return &s
	}
	lines := make([]canonLine, 0, len(in.Lines))
	for _, l := range in.Lines {
		cm := l.CaptureMethod
		if cm == "" {
			cm = domain.CaptureMethodManual
		}
		curr := trimPtr(l.Currency)
		if curr != nil {
			u := strings.ToUpper(*curr)
			curr = &u
		}
		lineOpID := l.OperationID
		if lineOpID != nil && in.OperationID != nil && *lineOpID == *in.OperationID {
			lineOpID = nil
		}
		lines = append(lines, canonLine{
			OrderItemID:           l.OrderItemID,
			ItemID:                l.ItemID,
			DestinationLocationID: l.DestinationLocationID,
			CountedQty:            l.CountedQty,
			ReceivedQty:           l.ReceivedQty,
			CaptureMethod:         cm,
			UnitCost:              trimPtr(l.UnitCost),
			Currency:              curr,
			BatchCode:             trimPtr(l.BatchCode),
			ExpiresAt:             trimPtr(l.ExpiresAt),
			OperationID:           lineOpID,
		})
	}
	slices.SortFunc(lines, func(a, b canonLine) int {
		var aOI, bOI, aItem, bItem uuid.UUID
		if a.OrderItemID != nil {
			aOI = *a.OrderItemID
		}
		if b.OrderItemID != nil {
			bOI = *b.OrderItemID
		}
		if c := bytes.Compare(aOI[:], bOI[:]); c != 0 {
			return c
		}
		if a.ItemID != nil {
			aItem = *a.ItemID
		}
		if b.ItemID != nil {
			bItem = *b.ItemID
		}
		return bytes.Compare(aItem[:], bItem[:])
	})
	raw, err := json.Marshal(struct {
		OrderID         uuid.UUID   `json:"orderId"`
		ExpectedVersion *int        `json:"expectedVersion,omitempty"`
		Lines           []canonLine `json:"lines"`
	}{
		OrderID:         orderID,
		ExpectedVersion: in.ExpectedVersion,
		Lines:           lines,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ReceiveTx executes physical/blind receiving inside the caller's transaction (human-only).
func (s *RestockService) ReceiveTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
	in ReceiveRestockOrderInput,
	manageReceipt bool,
) (domain.ReceiveRestockOrderResult, int64, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.ReceiveRestockOrderResult{}, 0, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, err
	}
	if s.movements == nil || s.incidents == nil {
		return domain.ReceiveRestockOrderResult{}, 0, errors.New("restock service is misconfigured: nil movement or incident service")
	}
	if tx == nil {
		return domain.ReceiveRestockOrderResult{}, 0, errors.New("restock transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(orderID) {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: orderId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion != nil && *in.ExpectedVersion < 1 {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	if in.OperationID != nil && !domain.IsValidUUIDv7(*in.OperationID) {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: operationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if len(in.Lines) == 0 {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: at least one receive line is required", domain.ErrValidation)
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, useAccessReq); err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, err
	}

	var reqHash string
	if in.OperationID != nil {
		var err error
		reqHash, err = ComputeReceiveRestockOrderRequestHash(orderID, in)
		if err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, err
		}
	}
	if manageReceipt && in.OperationID != nil {
		if err := s.repo.LockOperationIdempotency(ctx, tx, workspaceID, *in.OperationID); err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("lock operation idempotency: %w", err)
		}
		rec, recErr := s.repo.GetOperationReceipt(ctx, tx, workspaceID, *in.OperationID)
		if recErr == nil {
			if rec.Action != "ReceiveRestockOrder" || rec.Status != "applied" {
				return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{Field: "operationId", Message: "operationId was already used for a different operation.", Unprocessable: true}
			}
			var stored restockReceiveReceiptPayload
			if err := json.Unmarshal(rec.ResponseJSON, &stored); err != nil || stored.RequestHash != reqHash {
				return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{Field: "operationId", Message: "operationId was already used with different receive parameters.", Unprocessable: true}
			}
			stored.Result.IdempotentReplay = true
			var replayCursor int64
			if stored.Cursor != nil {
				replayCursor = *stored.Cursor
			}
			return stored.Result, replayCursor, nil
		}
		if !errors.Is(recErr, pgx.ErrNoRows) {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("check operation receipt: %w", recErr)
		}
	}

	order, err := s.repo.GetRestockOrderForUpdate(ctx, tx, workspaceID, orderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ReceiveRestockOrderResult{}, 0, domain.ErrNotFound
		}
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("lock restock order: %w", err)
	}
	if in.ExpectedVersion != nil && order.Version != *in.ExpectedVersion {
		return domain.ReceiveRestockOrderResult{}, 0, domain.ErrVersionConflict
	}
	if order.Status != domain.RestockStatusSent && order.Status != domain.RestockStatusReceiving {
		return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{
			Field:         "status",
			Message:       "Only sent or receiving restock orders can be received.",
			Unprocessable: true,
		}
	}

	orderItems, err := s.repo.ListRestockOrderItems(ctx, tx, workspaceID, orderID)
	if err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("list restock order items: %w", err)
	}
	if len(orderItems) == 0 {
		return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{
			Field:         "items",
			Message:       "Restock order has no items to receive.",
			Unprocessable: true,
		}
	}

	byOrderItemID := make(map[uuid.UUID]domain.RestockOrderItem, len(orderItems))
	byItemID := make(map[uuid.UUID]domain.RestockOrderItem, len(orderItems))
	allOrderItemIDs := make([]uuid.UUID, 0, len(orderItems))
	for _, oi := range orderItems {
		byOrderItemID[oi.ID] = oi
		byItemID[oi.ItemID] = oi
		allOrderItemIDs = append(allOrderItemIDs, oi.ItemID)
	}
	// Lock all order items FOR SHARE before reading default locations and validating active state.
	itemsByID, err := s.repo.LockItemsForShare(ctx, tx, workspaceID, allOrderItemIDs)
	if err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("lock restock items: %w", err)
	}
	for _, oi := range orderItems {
		it, ok := itemsByID[oi.ItemID]
		if !ok {
			return domain.ReceiveRestockOrderResult{}, 0, domain.ErrNotFound
		}
		if it.Status != domain.StatusActive {
			return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{
				Field:         "itemId",
				Message:       "Cannot receive restock order containing an inactive item.",
				Unprocessable: true,
			}
		}
	}

	type resolvedReceiveLine struct {
		orderItem domain.RestockOrderItem
		destLocID *uuid.UUID
		qty       int
		capMethod domain.CaptureMethod
		unitCost  *string
		currency  *string
		batchCode *string
		expiresAt *string
		opID      *uuid.UUID
	}
	seenOrderItems := make(map[uuid.UUID]bool, len(orderItems))
	resolved := make([]resolvedReceiveLine, 0, len(in.Lines))

	for i, raw := range in.Lines {
		var oi domain.RestockOrderItem
		var found bool
		if raw.OrderItemID != nil {
			if !domain.IsValidUUIDv7(*raw.OrderItemID) {
				return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].orderItemId must be a valid UUIDv7", domain.ErrValidation, i)
			}
			oi, found = byOrderItemID[*raw.OrderItemID]
			if found && raw.ItemID != nil && *raw.ItemID != oi.ItemID {
				return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].itemId does not match orderItemId", domain.ErrValidation, i)
			}
		} else if raw.ItemID != nil {
			if !domain.IsValidUUIDv7(*raw.ItemID) {
				return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].itemId must be a valid UUIDv7", domain.ErrValidation, i)
			}
			oi, found = byItemID[*raw.ItemID]
		} else {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d] requires orderItemId or itemId", domain.ErrValidation, i)
		}
		if !found {
			return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{
				Field:         "lines",
				Message:       "Receive line does not belong to this restock order.",
				Unprocessable: true,
			}
		}
		if seenOrderItems[oi.ID] {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: duplicate order line in receive submission", domain.ErrValidation)
		}
		seenOrderItems[oi.ID] = true

		var qty int
		switch {
		case raw.CountedQty != nil:
			qty = *raw.CountedQty
		case raw.ReceivedQty != nil && !order.BlindReceiving:
			qty = *raw.ReceivedQty
		case order.BlindReceiving:
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].countedQty is required when blindReceiving is enabled", domain.ErrValidation, i)
		default:
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].countedQty or lines[%d].receivedQty is required", domain.ErrValidation, i, i)
		}
		if qty < 0 || qty > domain.MaxInt32Qty {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].countedQty must be between 0 and %d", domain.ErrValidation, i, domain.MaxInt32Qty)
		}

		cm := raw.CaptureMethod
		if cm == "" {
			cm = domain.CaptureMethodManual
		}
		if !cm.Valid() {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].captureMethod %q is unsupported", domain.ErrValidation, i, cm)
		}

		destLocID := oi.DestinationLocationID
		if raw.DestinationLocationID != nil {
			if !domain.IsValidUUIDv7(*raw.DestinationLocationID) {
				return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].destinationLocationId must be a valid UUIDv7", domain.ErrValidation, i)
			}
			destLocID = raw.DestinationLocationID
		}
		if destLocID == nil {
			destLocID = itemsByID[oi.ItemID].DefaultLocationID
		}
		if qty > 0 && destLocID == nil {
			return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{
				Field:         "destinationLocationId",
				Message:       "destinationLocationId is required to receive stock into inventory.",
				Unprocessable: true,
			}
		}

		unitCost, currency, err := mergeMoneyPair(raw.UnitCost, raw.Currency, oi.UnitCost, oi.Currency)
		if err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, err
		}
		batchCode, expiresAt, err := mergeBatchPair(raw.BatchCode, raw.ExpiresAt, oi.BatchCode, oi.ExpiresAt)
		if err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, err
		}

		opID := in.OperationID
		if raw.OperationID != nil {
			if !domain.IsValidUUIDv7(*raw.OperationID) {
				return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("%w: lines[%d].operationId must be a valid UUIDv7", domain.ErrValidation, i)
			}
			opID = raw.OperationID
		}

		resolved = append(resolved, resolvedReceiveLine{
			orderItem: oi,
			destLocID: destLocID,
			qty:       qty,
			capMethod: cm,
			unitCost:  unitCost,
			currency:  currency,
			batchCode: batchCode,
			expiresAt: expiresAt,
			opID:      opID,
		})
	}
	if len(seenOrderItems) != len(orderItems) {
		return domain.ReceiveRestockOrderResult{}, 0, &domain.RuleError{
			Field:         "lines",
			Message:       "All restock order lines must be reported when receiving the order.",
			Unprocessable: true,
		}
	}

	// Deterministic order (item_id ASC, destination_location_id ASC) prevents lock-order deadlocks.
	// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
	slices.SortFunc(resolved, func(a, b resolvedReceiveLine) int {
		if c := bytes.Compare(a.orderItem.ItemID[:], b.orderItem.ItemID[:]); c != 0 {
			return c
		}
		var aLoc, bLoc uuid.UUID
		if a.destLocID != nil {
			aLoc = *a.destLocID
		}
		if b.destLocID != nil {
			bLoc = *b.destLocID
		}
		return bytes.Compare(aLoc[:], bLoc[:])
	})

	// Enforce strict lock order upfront: restock_orders -> items (id ASC) -> locations (id ASC) -> stock_balances -> batches -> mag_sync_log.
	allLocIDs := make([]uuid.UUID, 0, len(resolved))
	for _, line := range resolved {
		if line.destLocID != nil {
			allLocIDs = append(allLocIDs, *line.destLocID)
		}
	}
	locStatuses, err := s.repo.LockLocationsForShare(ctx, tx, workspaceID, allLocIDs)
	if err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("lock restock locations: %w", err)
	}
	for _, line := range resolved {
		if line.destLocID != nil {
			if err := verifyLockedLocation(locStatuses, *line.destLocID, "destinationLocationId"); err != nil {
				return domain.ReceiveRestockOrderResult{}, 0, err
			}
		}
	}

	now := s.now().UTC()
	txCtx, collector, ownSync := WithDeferredSyncChanges(ctx)
	updatedItems := make([]domain.RestockOrderItem, 0, len(resolved))
	movements := []domain.Movement{}
	incidents := []domain.Incident{}

	for _, line := range resolved {
		counted := line.qty
		discrepancy := counted - line.orderItem.RequestedQty

		if counted > 0 {
			orderIDCopy := order.ID
			movRes, _, err := s.movements.RecordTx(txCtx, tx, principal, workspaceID, RecordMovementInput{
				ItemID:         line.orderItem.ItemID,
				LocationID:     *line.destLocID,
				MovementKind:   domain.MovementPurchaseIn,
				CaptureMethod:  line.capMethod,
				QtyDelta:       counted,
				BatchCode:      line.batchCode,
				ExpiresAt:      line.expiresAt,
				UnitCost:       line.unitCost,
				Currency:       line.currency,
				RestockOrderID: &orderIDCopy,
				OperationID:    line.opID,
				OccurredAt:     &now,
			}, false)
			if err != nil {
				return domain.ReceiveRestockOrderResult{}, 0, err
			}
			movements = append(movements, movRes.Movements...)
		}

		updatedItem, err := s.repo.UpdateRestockOrderItemReceipt(ctx, tx, domain.RestockOrderItem{
			ID:                    line.orderItem.ID,
			WorkspaceID:           workspaceID,
			OrderID:               order.ID,
			ItemID:                line.orderItem.ItemID,
			DestinationLocationID: line.destLocID,
			RequestedQty:          line.orderItem.RequestedQty,
			CountedQty:            &counted,
			ReceivedQty:           counted,
			DiscrepancyQty:        &discrepancy,
			UnitCost:              line.unitCost,
			Currency:              line.currency,
			BatchCode:             line.batchCode,
			ExpiresAt:             line.expiresAt,
		})
		if err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, err
		}
		updatedItems = append(updatedItems, updatedItem)

		if discrepancy != 0 {
			orderIDCopy := order.ID
			itemIDCopy := line.orderItem.ItemID
			prefix := "Restock receiving"
			if order.BlindReceiving {
				prefix = "Blind receiving"
			}
			note := fmt.Sprintf("%s quantity mismatch: counted %d vs requested %d (discrepancy %+d).", prefix, counted, line.orderItem.RequestedQty, discrepancy)
			inc, _, err := s.incidents.CreateTx(txCtx, tx, principal, workspaceID, CreateIncidentInput{
				IncidentType:   domain.IncidentQuantityMismatch,
				ItemID:         &itemIDCopy,
				LocationID:     line.destLocID,
				RestockOrderID: &orderIDCopy,
				Notes:          &note,
			})
			if err != nil {
				return domain.ReceiveRestockOrderResult{}, 0, err
			}
			incidents = append(incidents, inc)
		}
	}

	receivedOrder, err := s.repo.MarkRestockOrderReceived(ctx, tx, workspaceID, order.ID, now)
	if err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("mark restock order received: %w", err)
	}

	userID := principal.UserID
	entityID := receivedOrder.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID: workspaceID,
		ActorUserID: &userID,
		EventType:   "restock_order.received",
		EntityType:  "restock_order",
		EntityID:    &entityID,
		Metadata: map[string]any{
			"lineCount":        len(updatedItems),
			"movementCount":    len(movements),
			"discrepancyCount": len(incidents),
			"blindReceiving":   receivedOrder.BlindReceiving,
			"version":          receivedOrder.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	if _, err := emitSyncChange(txCtx, tx, s.repo, workspaceID, "inventory", "restock_order", receivedOrder.ID, "upsert", receivedOrder, now); err != nil {
		return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("append restock_order sync change: %w", err)
	}
	for _, it := range updatedItems {
		if _, err := emitSyncChange(txCtx, tx, s.repo, workspaceID, "inventory", "restock_order_item", it.ID, "upsert", it, now); err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("append restock_order_item sync change: %w", err)
		}
	}
	var maxSeq int64
	if ownSync {
		var flushErr error
		maxSeq, flushErr = FlushDeferredSyncChanges(ctx, tx, s.repo, collector)
		if flushErr != nil {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("flush restock sync changes: %w", flushErr)
		}
	}

	result := domain.ReceiveRestockOrderResult{
		RestockOrderWithItems: domain.RestockOrderWithItems{
			RestockOrder: receivedOrder,
			Items:        updatedItems,
		},
		Movements: movements,
		Incidents: incidents,
	}
	if manageReceipt && in.OperationID != nil {
		cursorCopy := maxSeq
		receiptBytes, err := json.Marshal(restockReceiveReceiptPayload{
			OperationID: *in.OperationID,
			Status:      "applied",
			Cursor:      &cursorCopy,
			RequestHash: reqHash,
			Result:      result,
		})
		if err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("marshal restock receive receipt: %w", err)
		}
		if err := s.repo.InsertOperationReceipt(ctx, tx, workspaceID, *in.OperationID, "ReceiveRestockOrder", "applied", nil, receiptBytes, now); err != nil {
			return domain.ReceiveRestockOrderResult{}, 0, fmt.Errorf("insert restock receive receipt: %w", err)
		}
	}

	return result, maxSeq, nil
}

func normalizeRestockNotes(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	clean, err := domain.SanitizeText(*raw)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, nil
	}
	if len(clean) > domain.MaxNotesBytes {
		return nil, fmt.Errorf("%w: notes must be <= %d bytes", domain.ErrValidation, domain.MaxNotesBytes)
	}
	return &clean, nil
}

func validateAndBuildRestockItems(workspaceID, orderID uuid.UUID, inputs []RestockOrderItemInput) ([]domain.RestockOrderItem, error) {
	if len(inputs) == 0 {
		return nil, fmt.Errorf("%w: at least one restock order item is required", domain.ErrValidation)
	}
	seenItemIDs := make(map[uuid.UUID]struct{}, len(inputs))
	seenLineIDs := make(map[uuid.UUID]struct{}, len(inputs))
	out := make([]domain.RestockOrderItem, 0, len(inputs))

	for i, raw := range inputs {
		if !domain.IsValidUUIDv7(raw.ItemID) {
			return nil, fmt.Errorf("%w: items[%d].itemId must be a valid UUIDv7", domain.ErrValidation, i)
		}
		if _, dup := seenItemIDs[raw.ItemID]; dup {
			return nil, fmt.Errorf("%w: duplicate itemId %s in restock order", domain.ErrValidation, raw.ItemID)
		}
		seenItemIDs[raw.ItemID] = struct{}{}

		if raw.DestinationLocationID != nil && !domain.IsValidUUIDv7(*raw.DestinationLocationID) {
			return nil, fmt.Errorf("%w: items[%d].destinationLocationId must be a valid UUIDv7", domain.ErrValidation, i)
		}
		if raw.RequestedQty <= 0 || raw.RequestedQty > domain.MaxInt32Qty {
			return nil, fmt.Errorf("%w: items[%d].requestedQty must be between 1 and %d", domain.ErrValidation, i, domain.MaxInt32Qty)
		}

		unitCost, err := normalizeOptionalDecimal(raw.UnitCost)
		if err != nil {
			return nil, err
		}
		currency, err := normalizeOptionalCurrency(raw.Currency)
		if err != nil {
			return nil, err
		}
		if err := domain.ValidateMoneyCurrencyPair([]*string{unitCost}, currency); err != nil {
			return nil, err
		}

		batchCode, expiresAt, err := mergeBatchPair(raw.BatchCode, raw.ExpiresAt, nil, nil)
		if err != nil {
			return nil, err
		}

		var lineID uuid.UUID
		if raw.ID != nil {
			if !domain.IsValidUUIDv7(*raw.ID) {
				return nil, fmt.Errorf("%w: items[%d].id must be a valid UUIDv7", domain.ErrValidation, i)
			}
			lineID = *raw.ID
		} else {
			lineID, err = uuid.NewV7()
			if err != nil {
				return nil, fmt.Errorf("generate restock order item id: %w", err)
			}
		}
		if _, dup := seenLineIDs[lineID]; dup {
			return nil, fmt.Errorf("%w: duplicate items[%d].id", domain.ErrValidation, i)
		}
		seenLineIDs[lineID] = struct{}{}

		out = append(out, domain.RestockOrderItem{
			ID:                    lineID,
			WorkspaceID:           workspaceID,
			OrderID:               orderID,
			ItemID:                raw.ItemID,
			DestinationLocationID: raw.DestinationLocationID,
			RequestedQty:          raw.RequestedQty,
			UnitCost:              unitCost,
			Currency:              currency,
			BatchCode:             batchCode,
			ExpiresAt:             expiresAt,
		})
	}
	return out, nil
}

func mergeMoneyPair(overrideCost, overrideCurr, fallbackCost, fallbackCurr *string) (*string, *string, error) {
	rawCost := fallbackCost
	if overrideCost != nil {
		rawCost = overrideCost
	}
	rawCurr := fallbackCurr
	if overrideCurr != nil {
		rawCurr = overrideCurr
	}
	unitCost, err := normalizeOptionalDecimal(rawCost)
	if err != nil {
		return nil, nil, err
	}
	currency, err := normalizeOptionalCurrency(rawCurr)
	if err != nil {
		return nil, nil, err
	}
	if err := domain.ValidateMoneyCurrencyPair([]*string{unitCost}, currency); err != nil {
		return nil, nil, err
	}
	return unitCost, currency, nil
}

func mergeBatchPair(overrideCode, overrideExp, fallbackCode, fallbackExp *string) (*string, *string, error) {
	rawCode := fallbackCode
	if overrideCode != nil {
		rawCode = overrideCode
	}
	rawExp := fallbackExp
	if overrideExp != nil {
		rawExp = overrideExp
	}
	code, err := normalizeOptionalTrimmed(rawCode)
	if err != nil {
		return nil, nil, err
	}
	if code != nil && (*code == "" || len(*code) > domain.MaxCodeBytes) {
		return nil, nil, fmt.Errorf("%w: batchCode must be between 1 and %d bytes", domain.ErrValidation, domain.MaxCodeBytes)
	}
	var expStr *string
	if rawExp != nil {
		d, err := domain.ParseCivilDate(*rawExp)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: invalid expiresAt (%s)", domain.ErrValidation, strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "))
		}
		s := d.Format(time.DateOnly)
		expStr = &s
	}
	if (code == nil) != (expStr == nil) {
		return nil, nil, fmt.Errorf("%w: batchCode and expiresAt must be provided together", domain.ErrValidation)
	}
	return code, expStr, nil
}
