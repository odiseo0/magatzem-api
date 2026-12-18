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
	candidate, actorUserID, integrationTokenID, err := s.prepareCreateSupplier(principal, workspaceID, in)
	if err != nil {
		return domain.Supplier{}, err
	}

	now := s.now().UTC()
	var created domain.Supplier
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execCreateSupplierTx(ctx, tx, principal, workspaceID, candidate, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		created = saved
		return nil
	})
	if err != nil {
		return domain.Supplier{}, err
	}
	return created, nil
}

// CreateTx creates a supplier inside a caller-supplied transaction and returns its sync_change_log seq.
func (s *SupplierService) CreateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateSupplierInput,
) (domain.Supplier, int64, error) {
	if tx == nil {
		return domain.Supplier{}, 0, errors.New("supplier transaction is nil")
	}
	candidate, actorUserID, integrationTokenID, err := s.prepareCreateSupplier(principal, workspaceID, in)
	if err != nil {
		return domain.Supplier{}, 0, err
	}
	return s.execCreateSupplierTx(ctx, tx, principal, workspaceID, candidate, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *SupplierService) prepareCreateSupplier(
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateSupplierInput,
) (domain.Supplier, *uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Supplier{}, nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Supplier{}, nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.Supplier{}, nil, nil, err
	}

	var supID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.Supplier{}, nil, nil, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		supID = *in.ID
	} else {
		supID, err = uuid.NewV7()
		if err != nil {
			return domain.Supplier{}, nil, nil, fmt.Errorf("generate supplier id: %w", err)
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
		return domain.Supplier{}, nil, nil, err
	}
	return candidate, actorUserID, integrationTokenID, nil
}

func (s *SupplierService) execCreateSupplierTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	candidate domain.Supplier,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.Supplier, int64, error) {
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.Supplier{}, 0, err
	}

	saved, err := s.repo.InsertSupplier(ctx, tx, candidate, now)
	if err != nil {
		return domain.Supplier{}, 0, err
	}

	seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "supplier", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.Supplier{}, 0, fmt.Errorf("append supplier sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "supplier.created",
		EntityType:         "supplier",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"name":    saved.Name,
			"version": saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Supplier{}, 0, fmt.Errorf("record audit event: %w", err)
	}
	return saved, seq, nil
}

// Update modifies a supplier with live RBAC, optimistic locking (expectedVersion), sync log, and audit.
func (s *SupplierService) Update(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, supplierID uuid.UUID,
	in UpdateSupplierInput,
) (domain.Supplier, error) {
	actorUserID, integrationTokenID, err := s.prepareUpdateSupplier(principal, workspaceID, supplierID, in)
	if err != nil {
		return domain.Supplier{}, err
	}

	now := s.now().UTC()
	var updated domain.Supplier
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execUpdateSupplierTx(ctx, tx, principal, workspaceID, supplierID, in, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		updated = saved
		return nil
	})
	if err != nil {
		return domain.Supplier{}, err
	}
	return updated, nil
}

// UpdateTx modifies a supplier inside a caller-supplied transaction and returns its sync_change_log seq.
func (s *SupplierService) UpdateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, supplierID uuid.UUID,
	in UpdateSupplierInput,
) (domain.Supplier, int64, error) {
	if tx == nil {
		return domain.Supplier{}, 0, errors.New("supplier transaction is nil")
	}
	actorUserID, integrationTokenID, err := s.prepareUpdateSupplier(principal, workspaceID, supplierID, in)
	if err != nil {
		return domain.Supplier{}, 0, err
	}
	return s.execUpdateSupplierTx(ctx, tx, principal, workspaceID, supplierID, in, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *SupplierService) prepareUpdateSupplier(
	principal authdomain.Principal,
	workspaceID, supplierID uuid.UUID,
	in UpdateSupplierInput,
) (*uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(supplierID) {
		return nil, nil, fmt.Errorf("%w: supplierId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return nil, nil, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	if !hasSupplierPatchField(in) {
		return nil, nil, fmt.Errorf("%w: at least one field must be provided for update", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return nil, nil, err
	}

	if in.Name.Set && in.Name.Value == nil {
		return nil, nil, fmt.Errorf("%w: name cannot be null", domain.ErrValidation)
	}
	if in.Status.Set && in.Status.Value == nil {
		return nil, nil, fmt.Errorf("%w: status cannot be null", domain.ErrValidation)
	}
	return actorUserID, integrationTokenID, nil
}

func (s *SupplierService) execUpdateSupplierTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, supplierID uuid.UUID,
	in UpdateSupplierInput,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.Supplier, int64, error) {
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.Supplier{}, 0, err
	}

	current, err := s.repo.GetSupplierForUpdate(ctx, tx, workspaceID, supplierID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Supplier{}, 0, domain.ErrNotFound
		}
		return domain.Supplier{}, 0, fmt.Errorf("lock supplier: %w", err)
	}
	if current.Version != in.ExpectedVersion {
		return domain.Supplier{}, 0, domain.ErrVersionConflict
	}

	merged := applySupplierPatch(current, in)
	if err := domain.ValidateSupplier(&merged); err != nil {
		return domain.Supplier{}, 0, err
	}

	saved, err := s.repo.UpdateSupplier(ctx, tx, merged, now)
	if err != nil {
		return domain.Supplier{}, 0, err
	}

	seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "supplier", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.Supplier{}, 0, fmt.Errorf("append supplier sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "supplier.updated",
		EntityType:         "supplier",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"name":    saved.Name,
			"status":  string(saved.Status),
			"version": saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Supplier{}, 0, fmt.Errorf("record audit event: %w", err)
	}
	return saved, seq, nil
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
