package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// QuarantineBatchInput holds parameters for quarantining a batch.
type QuarantineBatchInput struct {
	ExpectedVersion  int
	QuarantineReason string
}

// ReleaseBatchInput holds parameters for releasing a quarantined batch back to active status.
type ReleaseBatchInput struct {
	ExpectedVersion int
}

// QuarantineBatch transitions a batch to quarantined with a mandatory reason, expectedVersion,
// live inventory_manage RBAC, sync_change_log, and audit_events inside a single transaction.
func (s *MovementService) QuarantineBatch(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	in QuarantineBatchInput,
) (domain.Batch, error) {
	reason, actorUserID, integrationTokenID, err := s.prepareQuarantineBatch(principal, workspaceID, batchID, in)
	if err != nil {
		return domain.Batch{}, err
	}

	now := s.now().UTC()
	var updated domain.Batch
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execQuarantineBatchTx(ctx, tx, principal, workspaceID, batchID, reason, in.ExpectedVersion, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		updated = saved
		return nil
	})
	if err != nil {
		return domain.Batch{}, err
	}
	return updated, nil
}

// QuarantineBatchTx transitions a batch to quarantined inside a caller-supplied transaction and returns its sync_change_log seq.
func (s *MovementService) QuarantineBatchTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	in QuarantineBatchInput,
) (domain.Batch, int64, error) {
	if tx == nil {
		return domain.Batch{}, 0, errors.New("batch transaction is nil")
	}
	reason, actorUserID, integrationTokenID, err := s.prepareQuarantineBatch(principal, workspaceID, batchID, in)
	if err != nil {
		return domain.Batch{}, 0, err
	}
	return s.execQuarantineBatchTx(ctx, tx, principal, workspaceID, batchID, reason, in.ExpectedVersion, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *MovementService) prepareQuarantineBatch(
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	in QuarantineBatchInput,
) (string, *uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return "", nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return "", nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(batchID) {
		return "", nil, nil, fmt.Errorf("%w: batchId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return "", nil, nil, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	reason, err := domain.SanitizeText(in.QuarantineReason)
	if err != nil {
		return "", nil, nil, err
	}
	if reason == "" || len(reason) > domain.MaxReasonBytes {
		return "", nil, nil, fmt.Errorf("%w: quarantineReason must be between 1 and %d bytes", domain.ErrValidation, domain.MaxReasonBytes)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return "", nil, nil, err
	}
	return reason, actorUserID, integrationTokenID, nil
}

func (s *MovementService) execQuarantineBatchTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	reason string,
	expectedVersion int,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.Batch, int64, error) {
	wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq)
	if err != nil {
		return domain.Batch{}, 0, err
	}
	localToday, err := domain.LocalToday(now, wsCtx.TimeZone)
	if err != nil {
		return domain.Batch{}, 0, err
	}

	current, err := s.repo.GetBatchForUpdate(ctx, tx, workspaceID, batchID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Batch{}, 0, domain.ErrNotFound
		}
		return domain.Batch{}, 0, fmt.Errorf("lock batch: %w", err)
	}
	if current.Version != expectedVersion {
		return domain.Batch{}, 0, domain.ErrVersionConflict
	}
	if current.Status == domain.BatchStatusDepleted {
		return domain.Batch{}, 0, &domain.RuleError{Field: "batchId", Message: "Cannot quarantine a depleted batch.", Unprocessable: true}
	}
	if current.Status == domain.BatchStatusQuarantined {
		return domain.Batch{}, 0, &domain.RuleError{Field: "batchId", Message: "Batch is already quarantined.", Unprocessable: true}
	}

	saved, err := s.repo.UpdateBatchQuarantineStatus(ctx, tx, workspaceID, batchID, domain.BatchStatusQuarantined, &reason, now)
	if err != nil {
		return domain.Batch{}, 0, fmt.Errorf("quarantine batch: %w", err)
	}

	seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "batch", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.Batch{}, 0, fmt.Errorf("append batch sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "batch.quarantined",
		EntityType:         "batch",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"itemId":     saved.ItemID.String(),
			"locationId": saved.LocationID.String(),
			"batchCode":  saved.BatchCode,
			"reason":     reason,
			"version":    saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Batch{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	attachExpiryBand(&saved, localToday)
	return saved, seq, nil
}

// ReleaseBatch restores a quarantined, non-expired, non-depleted batch back to active status.
func (s *MovementService) ReleaseBatch(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	in ReleaseBatchInput,
) (domain.Batch, error) {
	actorUserID, integrationTokenID, err := s.prepareReleaseBatch(principal, workspaceID, batchID, in)
	if err != nil {
		return domain.Batch{}, err
	}

	now := s.now().UTC()
	var updated domain.Batch
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execReleaseBatchTx(ctx, tx, principal, workspaceID, batchID, in.ExpectedVersion, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		updated = saved
		return nil
	})
	if err != nil {
		return domain.Batch{}, err
	}
	return updated, nil
}

// ReleaseBatchTx restores a quarantined batch inside a caller-supplied transaction and returns its sync_change_log seq.
func (s *MovementService) ReleaseBatchTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	in ReleaseBatchInput,
) (domain.Batch, int64, error) {
	if tx == nil {
		return domain.Batch{}, 0, errors.New("batch transaction is nil")
	}
	actorUserID, integrationTokenID, err := s.prepareReleaseBatch(principal, workspaceID, batchID, in)
	if err != nil {
		return domain.Batch{}, 0, err
	}
	return s.execReleaseBatchTx(ctx, tx, principal, workspaceID, batchID, in.ExpectedVersion, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *MovementService) prepareReleaseBatch(
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	in ReleaseBatchInput,
) (*uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(batchID) {
		return nil, nil, fmt.Errorf("%w: batchId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return nil, nil, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	return auditActor(principal, workspaceID)
}

func (s *MovementService) execReleaseBatchTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, batchID uuid.UUID,
	expectedVersion int,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.Batch, int64, error) {
	wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq)
	if err != nil {
		return domain.Batch{}, 0, err
	}
	localToday, err := domain.LocalToday(now, wsCtx.TimeZone)
	if err != nil {
		return domain.Batch{}, 0, err
	}

	current, err := s.repo.GetBatchForUpdate(ctx, tx, workspaceID, batchID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Batch{}, 0, domain.ErrNotFound
		}
		return domain.Batch{}, 0, fmt.Errorf("lock batch: %w", err)
	}
	if current.Version != expectedVersion {
		return domain.Batch{}, 0, domain.ErrVersionConflict
	}
	if current.Status != domain.BatchStatusQuarantined {
		return domain.Batch{}, 0, &domain.RuleError{Field: "batchId", Message: "Only quarantined batches can be released.", Unprocessable: true}
	}
	if current.QtyRemaining <= 0 {
		return domain.Batch{}, 0, &domain.RuleError{Field: "batchId", Message: "Cannot release a depleted batch.", Unprocessable: true}
	}
	expDate, err := domain.ParseCivilDate(current.ExpiresAt)
	if err != nil {
		return domain.Batch{}, 0, err
	}
	if expDate.Before(localToday) {
		return domain.Batch{}, 0, domain.ErrExpiredBatchBlocked
	}

	saved, err := s.repo.UpdateBatchQuarantineStatus(ctx, tx, workspaceID, batchID, domain.BatchStatusActive, nil, now)
	if err != nil {
		return domain.Batch{}, 0, fmt.Errorf("release batch: %w", err)
	}

	seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "batch", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.Batch{}, 0, fmt.Errorf("append batch sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "batch.released",
		EntityType:         "batch",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"itemId":     saved.ItemID.String(),
			"locationId": saved.LocationID.String(),
			"batchCode":  saved.BatchCode,
			"version":    saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Batch{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	attachExpiryBand(&saved, localToday)
	return saved, seq, nil
}
