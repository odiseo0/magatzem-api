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
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/rfid/domain"
	"github.com/odiseo0/magatzem-api/internal/rfid/repository"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

var (
	readOrRFIDIngestReq = wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{HumanPermission: wsdomain.PermInventoryRead, IntegrationScope: wsdomain.ScopeInventoryRead},
			{IntegrationScope: wsdomain.ScopeRFIDIngest},
		},
	}
	manageAccessReq = wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryManage,
		IntegrationScope: wsdomain.ScopeInventoryManage,
	}
	useOrRFIDIngestReq = wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{HumanPermission: wsdomain.PermInventoryUse, IntegrationScope: wsdomain.ScopeInventoryUse},
			{IntegrationScope: wsdomain.ScopeRFIDIngest},
		},
	}
)

// AuditRecorder persists audit events inside the caller's database transaction.
type AuditRecorder interface {
	Record(ctx context.Context, q db.DBTX, ev auditrepo.Event) error
}

// WorkspaceAuthorizer verifies live workspace permissions or integration scopes inside a DBTX.
type WorkspaceAuthorizer interface {
	AuthorizeTx(ctx context.Context, q db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

// CreateTagInput holds parameters for registering an RFID UHF/NFC tag.
type CreateTagInput struct {
	ID         *uuid.UUID
	EPC        string
	TID        *string
	TagType    domain.TagType
	TargetType domain.TargetType
	ItemID     *uuid.UUID
	ItemUOMID  *uuid.UUID
	BatchID    *uuid.UUID
	LocationID *uuid.UUID
	Status     *domain.TagStatus
}

// UpdateTagInput holds optimistic-locking patch fields for an existing RFID tag.
type UpdateTagInput struct {
	ExpectedVersion int
	EPC             *string
	TID             *string
	ClearTID        bool
	TagType         *domain.TagType
	TargetType      *domain.TargetType
	ItemID          *uuid.UUID
	ClearItemID     bool
	ItemUOMID       *uuid.UUID
	ClearItemUOMID  bool
	BatchID         *uuid.UUID
	ClearBatchID    bool
	LocationID      *uuid.UUID
	ClearLocationID bool
	Status          *domain.TagStatus
}

// Service coordinates RFID tag registration, EPC lookup, updates, sync_change_log, and audit_events.
type Service struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewService constructs an RFID tag application Service.
func NewService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *Service {
	return &Service{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

func (s *Service) ensureDeps() error {
	if s.pool == nil || s.repo == nil || s.audit == nil || s.authorizer == nil {
		return errors.New("rfid service is misconfigured: nil dependency")
	}
	return nil
}

// Create registers a new RFID tag binding inside a single transaction.
func (s *Service) Create(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateTagInput,
) (domain.RFIDTag, error) {
	if err := s.ensureDeps(); err != nil {
		return domain.RFIDTag{}, err
	}
	var out domain.RFIDTag
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.CreateTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return err
		}
		out = saved
		return nil
	})
	if err != nil {
		return domain.RFIDTag{}, err
	}
	return out, nil
}

// CreateTx registers a new RFID tag binding inside the caller's transaction.
func (s *Service) CreateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateTagInput,
) (domain.RFIDTag, int64, error) {
	if err := s.ensureDeps(); err != nil {
		return domain.RFIDTag{}, 0, err
	}
	if tx == nil {
		return domain.RFIDTag{}, 0, errors.New("rfid transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RFIDTag{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.RFIDTag{}, 0, err
	}

	var tagID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.RFIDTag{}, 0, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		tagID = *in.ID
	} else {
		tagID, err = uuid.NewV7()
		if err != nil {
			return domain.RFIDTag{}, 0, fmt.Errorf("generate rfid tag id: %w", err)
		}
	}

	status := domain.TagStatusActive
	if in.Status != nil {
		status = *in.Status
	}

	now := s.now().UTC()
	candidate := domain.RFIDTag{
		ID:          tagID,
		WorkspaceID: workspaceID,
		EPC:         in.EPC,
		TID:         in.TID,
		TagType:     in.TagType,
		TargetType:  in.TargetType,
		ItemID:      in.ItemID,
		ItemUOMID:   in.ItemUOMID,
		BatchID:     in.BatchID,
		LocationID:  in.LocationID,
		Status:      status,
		AssignedAt:  now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := domain.ValidateTag(&candidate); err != nil {
		return domain.RFIDTag{}, 0, err
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.RFIDTag{}, 0, err
	}

	saved, err := s.repo.InsertTag(ctx, tx, candidate)
	if err != nil {
		return domain.RFIDTag{}, 0, err
	}

	seq, err := invapp.EmitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "rfid_tag", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.RFIDTag{}, 0, fmt.Errorf("append rfid_tag sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "rfid_tag.registered",
		EntityType:         "rfid_tag",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"epc":        saved.EPC,
			"tagType":    string(saved.TagType),
			"targetType": string(saved.TargetType),
			"version":    saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.RFIDTag{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return saved, seq, nil
}

// LookupByEPC resolves an RFID tag by normalized EPC inside workspaceID (inventory_read or rfid:ingest).
func (s *Service) LookupByEPC(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	rawEPC string,
) (domain.RFIDTag, error) {
	if err := s.ensureDeps(); err != nil {
		return domain.RFIDTag{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RFIDTag{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	epc, err := domain.NormalizeCode(rawEPC, "epc", domain.MaxRFIDEPCBytes)
	if err != nil {
		return domain.RFIDTag{}, err
	}

	var tag domain.RFIDTag
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readOrRFIDIngestReq); err != nil {
			return err
		}
		found, err := s.repo.GetTagByEPC(ctx, tx, workspaceID, epc)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lookup rfid tag: %w", err)
		}
		tag = found
		return nil
	})
	if err != nil {
		return domain.RFIDTag{}, err
	}
	return tag, nil
}

// Update updates an RFID tag's status or target binding with expectedVersion optimistic locking.
func (s *Service) Update(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, tagID uuid.UUID,
	in UpdateTagInput,
) (domain.RFIDTag, error) {
	if err := s.ensureDeps(); err != nil {
		return domain.RFIDTag{}, err
	}
	var out domain.RFIDTag
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.UpdateTx(ctx, tx, principal, workspaceID, tagID, in)
		if err != nil {
			return err
		}
		out = saved
		return nil
	})
	if err != nil {
		return domain.RFIDTag{}, err
	}
	return out, nil
}

// UpdateTx updates an RFID tag inside the caller's transaction.
func (s *Service) UpdateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, tagID uuid.UUID,
	in UpdateTagInput,
) (domain.RFIDTag, int64, error) {
	if err := s.ensureDeps(); err != nil {
		return domain.RFIDTag{}, 0, err
	}
	if tx == nil {
		return domain.RFIDTag{}, 0, errors.New("rfid transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.RFIDTag{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(tagID) {
		return domain.RFIDTag{}, 0, fmt.Errorf("%w: tagId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return domain.RFIDTag{}, 0, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	if !hasTagPatchChanges(in) {
		return domain.RFIDTag{}, 0, fmt.Errorf("%w: at least one field must be provided for update", domain.ErrValidation)
	}

	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.RFIDTag{}, 0, err
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.RFIDTag{}, 0, err
	}

	// Read unlocked first to fail fast on missing/stale tags and learn existing FKs before locking in global order:
	// items (id ASC) -> item_uoms (id ASC) -> locations (id ASC) -> rfid_tags (id).
	// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
	unlocked, err := s.repo.GetTagByID(ctx, tx, workspaceID, tagID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.RFIDTag{}, 0, domain.ErrNotFound
		}
		return domain.RFIDTag{}, 0, fmt.Errorf("read rfid tag: %w", err)
	}
	if unlocked.Version != in.ExpectedVersion {
		return domain.RFIDTag{}, 0, domain.ErrVersionConflict
	}

	applyPatch := func(base domain.RFIDTag) domain.RFIDTag {
		merged := base
		if in.EPC != nil {
			merged.EPC = *in.EPC
		}
		if in.ClearTID {
			merged.TID = nil
		} else if in.TID != nil {
			merged.TID = in.TID
		}
		if in.TagType != nil {
			merged.TagType = *in.TagType
		}
		if in.TargetType != nil {
			merged.TargetType = *in.TargetType
		}
		if in.ClearItemID {
			merged.ItemID = nil
		} else if in.ItemID != nil {
			merged.ItemID = in.ItemID
		}
		if in.ClearItemUOMID {
			merged.ItemUOMID = nil
		} else if in.ItemUOMID != nil {
			merged.ItemUOMID = in.ItemUOMID
		}
		if in.ClearBatchID {
			merged.BatchID = nil
		} else if in.BatchID != nil {
			merged.BatchID = in.BatchID
		}
		if in.ClearLocationID {
			merged.LocationID = nil
		} else if in.LocationID != nil {
			merged.LocationID = in.LocationID
		}
		if in.Status != nil {
			merged.Status = *in.Status
		}
		return merged
	}

	candidate := applyPatch(unlocked)
	if err := domain.ValidateTag(&candidate); err != nil {
		return domain.RFIDTag{}, 0, err
	}

	var lockItemIDs, lockUOMIDs, lockLocIDs []uuid.UUID
	for _, ptr := range []*uuid.UUID{unlocked.ItemID, candidate.ItemID} {
		if ptr != nil {
			lockItemIDs = append(lockItemIDs, *ptr)
		}
	}
	for _, ptr := range []*uuid.UUID{unlocked.ItemUOMID, candidate.ItemUOMID} {
		if ptr != nil {
			lockUOMIDs = append(lockUOMIDs, *ptr)
		}
	}
	for _, ptr := range []*uuid.UUID{unlocked.LocationID, candidate.LocationID} {
		if ptr != nil {
			lockLocIDs = append(lockLocIDs, *ptr)
		}
	}
	if err := s.repo.LockItemsForShare(ctx, tx, workspaceID, lockItemIDs); err != nil {
		return domain.RFIDTag{}, 0, fmt.Errorf("lock rfid tag items: %w", err)
	}
	if err := s.repo.LockItemUOMsForShare(ctx, tx, workspaceID, lockUOMIDs); err != nil {
		return domain.RFIDTag{}, 0, fmt.Errorf("lock rfid tag item uoms: %w", err)
	}
	if _, err := s.repo.VerifyActiveLocations(ctx, tx, workspaceID, lockLocIDs); err != nil {
		return domain.RFIDTag{}, 0, fmt.Errorf("lock rfid tag locations: %w", err)
	}

	current, err := s.repo.GetTagByIDForUpdate(ctx, tx, workspaceID, tagID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.RFIDTag{}, 0, domain.ErrNotFound
		}
		return domain.RFIDTag{}, 0, fmt.Errorf("lock rfid tag: %w", err)
	}
	if current.Version != in.ExpectedVersion {
		return domain.RFIDTag{}, 0, domain.ErrVersionConflict
	}

	merged := applyPatch(current)
	if err := domain.ValidateTag(&merged); err != nil {
		return domain.RFIDTag{}, 0, err
	}

	now := s.now().UTC()
	updated, err := s.repo.UpdateTag(ctx, tx, merged, now)
	if err != nil {
		return domain.RFIDTag{}, 0, err
	}

	seq, err := invapp.EmitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "rfid_tag", updated.ID, "upsert", updated, now)
	if err != nil {
		return domain.RFIDTag{}, 0, fmt.Errorf("append rfid_tag sync change: %w", err)
	}

	entityID := updated.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "rfid_tag.updated",
		EntityType:         "rfid_tag",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"epc":     updated.EPC,
			"status":  string(updated.Status),
			"version": updated.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.RFIDTag{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return updated, seq, nil
}

func hasTagPatchChanges(in UpdateTagInput) bool {
	return in.EPC != nil ||
		in.TID != nil || in.ClearTID ||
		in.TagType != nil || in.TargetType != nil ||
		in.ItemID != nil || in.ClearItemID ||
		in.ItemUOMID != nil || in.ClearItemUOMID ||
		in.BatchID != nil || in.ClearBatchID ||
		in.LocationID != nil || in.ClearLocationID ||
		in.Status != nil
}

func auditActor(p authdomain.Principal, workspaceID uuid.UUID) (actorUserID, integrationTokenID *uuid.UUID, err error) {
	switch p.Kind {
	case authdomain.PrincipalUser:
		if !domain.IsValidUUIDv7(p.UserID) {
			return nil, nil, fmt.Errorf("%w: authenticated userId must be a valid UUIDv7", domain.ErrValidation)
		}
		id := p.UserID
		return &id, nil, nil
	case authdomain.PrincipalIntegrationToken:
		if !domain.IsValidUUIDv7(p.IntegrationTokenID) || p.WorkspaceID != workspaceID {
			return nil, nil, fmt.Errorf("%w: integration token is not valid for workspace", domain.ErrValidation)
		}
		id := p.IntegrationTokenID
		return nil, &id, nil
	default:
		return nil, nil, fmt.Errorf("%w: authenticated principal is required", domain.ErrValidation)
	}
}
