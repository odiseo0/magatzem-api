package application

import (
	"context"
	"errors"
	"fmt"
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

// ListSuppliersInput configures workspace-scoped supplier listing.
type ListSuppliersInput struct {
	Status *domain.RecordStatus
	Query  string
	Page   int
	Limit  int
}

// ListSuppliersResult carries paginated supplier records.
type ListSuppliersResult struct {
	Items []domain.Supplier
	Total int
	Page  int
	Limit int
}

// CreateSupplierInput holds parameters for creating a supplier.
type CreateSupplierInput struct {
	ID              *uuid.UUID
	Name            string
	PhoneCode       *string
	Phone           *string
	Email           *string
	AvgLeadTimeDays *int
	Notes           *string
	Status          *domain.RecordStatus
}

// UpdateSupplierInput holds optimistic-locking patch fields for an existing supplier.
type UpdateSupplierInput struct {
	ExpectedVersion int
	Name            domain.Optional[string]
	PhoneCode       domain.Optional[string]
	Phone           domain.Optional[string]
	Email           domain.Optional[string]
	AvgLeadTimeDays domain.Optional[int]
	Notes           domain.Optional[string]
	Status          domain.Optional[domain.RecordStatus]
}

// SupplierService coordinates supplier persistence, live RBAC, optimistic locking, sync log, and audit writes.
type SupplierService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewSupplierService constructs a SupplierService.
func NewSupplierService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *SupplierService {
	return &SupplierService{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *SupplierService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// List returns paginated suppliers matching in inside a repeatable-read snapshot with live RBAC authorization.
func (s *SupplierService) List(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in ListSuppliersInput,
) (ListSuppliersResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return ListSuppliersResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return ListSuppliersResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.Status != nil && !in.Status.Valid() {
		return ListSuppliersResult{}, fmt.Errorf("%w: unsupported status %q", domain.ErrValidation, *in.Status)
	}
	cleanQuery, err := domain.SanitizeText(in.Query)
	if err != nil {
		return ListSuppliersResult{}, err
	}
	if len(cleanQuery) > domain.MaxNameBytes {
		return ListSuppliersResult{}, fmt.Errorf("%w: q exceeds maximum length of %d bytes", domain.ErrValidation, domain.MaxNameBytes)
	}

	page, limit, offset, err := normalizePagination(in.Page, in.Limit)
	if err != nil {
		return ListSuppliersResult{}, err
	}

	filter := repository.SupplierFilter{
		Status: in.Status,
		Query:  cleanQuery,
	}

	var result ListSuppliersResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		items, total, err := s.repo.ListSuppliers(ctx, tx, workspaceID, filter, limit, offset)
		if err != nil {
			return fmt.Errorf("list suppliers: %w", err)
		}
		result = ListSuppliersResult{
			Items: items,
			Total: total,
			Page:  page,
			Limit: limit,
		}
		return nil
	})
	if err != nil {
		return ListSuppliersResult{}, err
	}
	return result, nil
}

// Create creates a supplier, validating live RBAC and emitting sync_change_log and audit_events in a single tx.
func (s *SupplierService) Create(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateSupplierInput,
) (domain.Supplier, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Supplier{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Supplier{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.Supplier{}, err
	}

	var supID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.Supplier{}, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		supID = *in.ID
	} else {
		supID, err = uuid.NewV7()
		if err != nil {
			return domain.Supplier{}, fmt.Errorf("generate supplier id: %w", err)
		}
	}

	status := domain.StatusActive
	if in.Status != nil {
		status = *in.Status
	}

	candidate := domain.Supplier{
		ID:              supID,
		WorkspaceID:     workspaceID,
		Name:            in.Name,
		PhoneCode:       in.PhoneCode,
		Phone:           in.Phone,
		Email:           in.Email,
		AvgLeadTimeDays: in.AvgLeadTimeDays,
		Notes:           in.Notes,
		Status:          status,
	}
	if err := domain.ValidateSupplier(&candidate); err != nil {
		return domain.Supplier{}, err
	}

	now := s.now().UTC()
	var created domain.Supplier
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
			return err
		}

		saved, err := s.repo.InsertSupplier(ctx, tx, candidate, now)
		if err != nil {
			return err
		}
		created = saved

		if _, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "supplier", created.ID, "upsert", created, now); err != nil {
			return fmt.Errorf("append supplier sync change: %w", err)
		}

		entityID := created.ID
		if err := s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID:        workspaceID,
			ActorUserID:        actorUserID,
			IntegrationTokenID: integrationTokenID,
			EventType:          "supplier.created",
			EntityType:         "supplier",
			EntityID:           &entityID,
			Metadata: map[string]any{
				"name":    created.Name,
				"version": created.Version,
			},
			OccurredAt: now,
		}); err != nil {
			return fmt.Errorf("record audit event: %w", err)
		}
		return nil
	})
	if err != nil {
		return domain.Supplier{}, err
	}
	return created, nil
}

// Update modifies a supplier with live RBAC, optimistic locking (expectedVersion), sync log, and audit.
func (s *SupplierService) Update(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, supplierID uuid.UUID,
	in UpdateSupplierInput,
) (domain.Supplier, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Supplier{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Supplier{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(supplierID) {
		return domain.Supplier{}, fmt.Errorf("%w: supplierId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return domain.Supplier{}, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	if !hasSupplierPatchField(in) {
		return domain.Supplier{}, fmt.Errorf("%w: at least one field must be provided for update", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.Supplier{}, err
	}

	if in.Name.Set && in.Name.Value == nil {
		return domain.Supplier{}, fmt.Errorf("%w: name cannot be null", domain.ErrValidation)
	}
	if in.Status.Set && in.Status.Value == nil {
		return domain.Supplier{}, fmt.Errorf("%w: status cannot be null", domain.ErrValidation)
	}

	now := s.now().UTC()
	var updated domain.Supplier
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
			return err
		}

		current, err := s.repo.GetSupplierForUpdate(ctx, tx, workspaceID, supplierID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lock supplier: %w", err)
		}
		if current.Version != in.ExpectedVersion {
			return domain.ErrVersionConflict
		}

		merged := applySupplierPatch(current, in)
		if err := domain.ValidateSupplier(&merged); err != nil {
			return err
		}

		saved, err := s.repo.UpdateSupplier(ctx, tx, merged, now)
		if err != nil {
			return err
		}
		updated = saved

		if _, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "supplier", updated.ID, "upsert", updated, now); err != nil {
			return fmt.Errorf("append supplier sync change: %w", err)
		}

		entityID := updated.ID
		if err := s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID:        workspaceID,
			ActorUserID:        actorUserID,
			IntegrationTokenID: integrationTokenID,
			EventType:          "supplier.updated",
			EntityType:         "supplier",
			EntityID:           &entityID,
			Metadata: map[string]any{
				"name":    updated.Name,
				"status":  string(updated.Status),
				"version": updated.Version,
			},
			OccurredAt: now,
		}); err != nil {
			return fmt.Errorf("record audit event: %w", err)
		}
		return nil
	})
	if err != nil {
		return domain.Supplier{}, err
	}
	return updated, nil
}

func hasSupplierPatchField(in UpdateSupplierInput) bool {
	return in.Name.Set ||
		in.PhoneCode.Set ||
		in.Phone.Set ||
		in.Email.Set ||
		in.AvgLeadTimeDays.Set ||
		in.Notes.Set ||
		in.Status.Set
}

func applySupplierPatch(cur domain.Supplier, in UpdateSupplierInput) domain.Supplier {
	next := cur
	if in.Name.Set && in.Name.Value != nil {
		next.Name = *in.Name.Value
	}
	if in.PhoneCode.Set {
		next.PhoneCode = in.PhoneCode.Value
	}
	if in.Phone.Set {
		next.Phone = in.Phone.Value
	}
	if in.Email.Set {
		next.Email = in.Email.Value
	}
	if in.AvgLeadTimeDays.Set {
		next.AvgLeadTimeDays = in.AvgLeadTimeDays.Value
	}
	if in.Notes.Set {
		next.Notes = in.Notes.Value
	}
	if in.Status.Set && in.Status.Value != nil {
		next.Status = *in.Status.Value
	}
	return next
}
