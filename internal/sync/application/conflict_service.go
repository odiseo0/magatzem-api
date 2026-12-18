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
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/sync/domain"
	syncrepo "github.com/odiseo0/magatzem-api/internal/sync/repository"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const maxConflictNoteBytes = 500

// ConflictReceiptRepository manages escalated sync receipt locking and resolution updates.
type ConflictReceiptRepository interface {
	LockOperationIdempotency(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID) error
	GetOperationReceiptForUpdate(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID) (syncrepo.StoredOperationReceipt, error)
	ResolveOperationReceipt(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID, resolutionKind string, resolutionNote *string, resolvedByUserID uuid.UUID, replacementOperationID *uuid.UUID, resolvedAt time.Time) error
	CountUnresolvedConflicts(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) (int, error)
}

// AuditRecorder persists audit events inside the caller's transaction.
type AuditRecorder interface {
	Record(ctx context.Context, q db.DBTX, ev auditrepo.Event) error
}

// ResolveConflictInput holds parameters for POST /v1/sync/conflicts/{operationId}/resolve.
type ResolveConflictInput struct {
	Resolution             domain.ResolutionKind
	Note                   *string
	ReplacementOperationID *uuid.UUID
}

// ConflictService handles online-only manual resolution of escalated sync operation conflicts.
type ConflictService struct {
	pool       *pgxpool.Pool
	receipts   ConflictReceiptRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewConflictService constructs a ConflictService.
func NewConflictService(
	pool *pgxpool.Pool,
	receipts ConflictReceiptRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *ConflictService {
	return &ConflictService{
		pool:       pool,
		receipts:   receipts,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *ConflictService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// ResolveConflict resolves an escalated conflict/rejected receipt inside a single ACID transaction (human-only).
func (s *ConflictService) ResolveConflict(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, operationID uuid.UUID,
	in ResolveConflictInput,
) (domain.ResolveConflictResult, error) {
	if s.pool == nil || s.receipts == nil || s.audit == nil || s.authorizer == nil {
		return domain.ResolveConflictResult{}, errors.New("sync conflict service is misconfigured: nil dependency")
	}
	if principal.Kind != authdomain.PrincipalUser || !invdomain.IsValidUUIDv7(principal.UserID) {
		return domain.ResolveConflictResult{}, wsdomain.ErrForbidden
	}
	if !invdomain.IsValidUUIDv7(workspaceID) {
		return domain.ResolveConflictResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !invdomain.IsValidUUIDv7(operationID) {
		return domain.ResolveConflictResult{}, fmt.Errorf("%w: operationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !in.Resolution.Valid() {
		return domain.ResolveConflictResult{}, fmt.Errorf("%w: resolution must be 'retry' or 'discard'", domain.ErrValidation)
	}

	var cleanNote *string
	if in.Note != nil {
		n, err := invdomain.SanitizeText(*in.Note)
		if err != nil {
			return domain.ResolveConflictResult{}, fmt.Errorf("%w: invalid note", domain.ErrValidation)
		}
		if len(n) > maxConflictNoteBytes {
			return domain.ResolveConflictResult{}, fmt.Errorf("%w: note must be <= %d bytes", domain.ErrValidation, maxConflictNoteBytes)
		}
		if n != "" {
			cleanNote = &n
		}
	}

	if in.ReplacementOperationID != nil {
		if !invdomain.IsValidUUIDv7(*in.ReplacementOperationID) {
			return domain.ResolveConflictResult{}, fmt.Errorf("%w: replacementOperationId must be a valid UUIDv7", domain.ErrValidation)
		}
		if in.Resolution != domain.ResolutionRetry {
			return domain.ResolveConflictResult{}, fmt.Errorf("%w: replacementOperationId is only allowed when resolution is 'retry'", domain.ErrValidation)
		}
	}

	now := s.now().UTC()
	var out domain.ResolveConflictResult

	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, humanManageAccessReq); err != nil {
			return err
		}
		if err := s.receipts.LockOperationIdempotency(ctx, tx, workspaceID, operationID); err != nil {
			return fmt.Errorf("lock operation idempotency: %w", err)
		}

		rec, err := s.receipts.GetOperationReceiptForUpdate(ctx, tx, workspaceID, operationID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lock operation receipt: %w", err)
		}
		if rec.Status == string(domain.ReceiptApplied) {
			return fmt.Errorf("%w: applied sync operation cannot be resolved as a conflict", domain.ErrUnprocessable)
		}

		if rec.ResolvedAt != nil {
			if sameResolution(rec, in.Resolution, cleanNote, in.ReplacementOperationID) {
				pending, err := s.receipts.CountUnresolvedConflicts(ctx, tx, workspaceID)
				if err != nil {
					return fmt.Errorf("count unresolved conflicts: %w", err)
				}
				resolvedBy := principal.UserID
				if rec.ResolvedByUserID != nil {
					resolvedBy = *rec.ResolvedByUserID
				}
				out = domain.ResolveConflictResult{
					OperationID:            operationID,
					Action:                 rec.Action,
					Status:                 domain.ReceiptStatus(rec.Status),
					ResolutionKind:         domain.ResolutionKind(*rec.ResolutionKind),
					ResolutionNote:         rec.ResolutionNote,
					ResolvedByUserID:       resolvedBy,
					ResolvedAt:             *rec.ResolvedAt,
					ReplacementOperationID: rec.ReplacementOperationID,
					PendingReviewCount:     pending,
					IdempotentReplay:       true,
				}
				return nil
			}
			return fmt.Errorf("%w: conflict receipt was already resolved with different parameters", domain.ErrConflict)
		}

		if err := s.receipts.ResolveOperationReceipt(
			ctx,
			tx,
			workspaceID,
			operationID,
			string(in.Resolution),
			cleanNote,
			principal.UserID,
			in.ReplacementOperationID,
			now,
		); err != nil {
			return fmt.Errorf("resolve operation receipt: %w", err)
		}

		pending, err := s.receipts.CountUnresolvedConflicts(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("count unresolved conflicts: %w", err)
		}

		entityID := operationID
		userID := principal.UserID
		meta := map[string]any{
			"action":             rec.Action,
			"previousStatus":     rec.Status,
			"resolution":         string(in.Resolution),
			"pendingReviewCount": pending,
		}
		if in.ReplacementOperationID != nil {
			meta["replacementOperationId"] = in.ReplacementOperationID.String()
		}
		if err := s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &userID,
			EventType:   "sync.conflict_resolved",
			EntityType:  "sync_operation_receipt",
			EntityID:    &entityID,
			Metadata:    meta,
			OccurredAt:  now,
		}); err != nil {
			return fmt.Errorf("record conflict resolution audit event: %w", err)
		}

		out = domain.ResolveConflictResult{
			OperationID:            operationID,
			Action:                 rec.Action,
			Status:                 domain.ReceiptStatus(rec.Status),
			ResolutionKind:         in.Resolution,
			ResolutionNote:         cleanNote,
			ResolvedByUserID:       principal.UserID,
			ResolvedAt:             now,
			ReplacementOperationID: in.ReplacementOperationID,
			PendingReviewCount:     pending,
		}
		return nil
	})
	if err != nil {
		return domain.ResolveConflictResult{}, err
	}
	return out, nil
}

func sameResolution(
	rec syncrepo.StoredOperationReceipt,
	kind domain.ResolutionKind,
	note *string,
	repl *uuid.UUID,
) bool {
	if rec.ResolutionKind == nil || *rec.ResolutionKind != string(kind) {
		return false
	}
	if !equalOptString(rec.ResolutionNote, note) {
		return false
	}
	return equalOptUUID(rec.ReplacementOperationID, repl)
}

func equalOptString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func equalOptUUID(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
