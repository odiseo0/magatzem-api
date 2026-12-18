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

// StartCycleCountInput configures opening a cycle count session.
type StartCycleCountInput struct {
	ID         *uuid.UUID
	LocationID *uuid.UUID
	ABCScope   *domain.ABCScope
}

// CycleCountLineInput represents a single counted SKU/location entry in a cycle count submission.
type CycleCountLineInput struct {
	ID            *uuid.UUID
	ItemID        uuid.UUID
	LocationID    *uuid.UUID
	CountedQty    int
	CaptureMethod domain.CaptureMethod
}

// SubmitCycleCountInput holds lines submitted to finalize a cycle count.
type SubmitCycleCountInput struct {
	Lines            []CycleCountLineInput
	Reason           *string
	OperationID      *uuid.UUID
	AutoCreate       bool
	HeaderLocationID *uuid.UUID
	HeaderABCScope   *domain.ABCScope
}

// CycleCountService coordinates cycle count sessions and Kardex adjustment generation.
type CycleCountService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	movements  *MovementService
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewCycleCountService constructs a CycleCountService.
func NewCycleCountService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	movements *MovementService,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *CycleCountService {
	return &CycleCountService{
		pool:       pool,
		repo:       repo,
		movements:  movements,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *CycleCountService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Start opens a new in_progress cycle count session (human-only).
func (s *CycleCountService) Start(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in StartCycleCountInput,
) (domain.CycleCount, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.CycleCount{}, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.CycleCount{}, err
	}

	var out domain.CycleCount
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		cc, _, err := s.StartTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return err
		}
		out = cc
		return nil
	})
	if err != nil {
		return domain.CycleCount{}, err
	}
	return out, nil
}

// StartTx opens a new in_progress cycle count session inside the caller's transaction (human-only).
func (s *CycleCountService) StartTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in StartCycleCountInput,
) (domain.CycleCount, int64, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.CycleCount{}, 0, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.CycleCount{}, 0, err
	}
	if tx == nil {
		return domain.CycleCount{}, 0, errors.New("cycle count transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.CycleCount{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	var ccID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.CycleCount{}, 0, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		ccID = *in.ID
	} else {
		var err error
		ccID, err = uuid.NewV7()
		if err != nil {
			return domain.CycleCount{}, 0, fmt.Errorf("generate cycleCount id: %w", err)
		}
	}

	if in.LocationID != nil && !domain.IsValidUUIDv7(*in.LocationID) {
		return domain.CycleCount{}, 0, fmt.Errorf("%w: locationId must be a valid UUIDv7", domain.ErrValidation)
	}
	scope := domain.ABCScopeAll
	if in.ABCScope != nil {
		if !in.ABCScope.Valid() {
			return domain.CycleCount{}, 0, fmt.Errorf("%w: unsupported abcScope %q", domain.ErrValidation, *in.ABCScope)
		}
		scope = *in.ABCScope
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, useAccessReq); err != nil {
		return domain.CycleCount{}, 0, err
	}

	if in.LocationID != nil {
		statuses, err := s.repo.LockLocationsForShare(ctx, tx, workspaceID, []uuid.UUID{*in.LocationID})
		if err != nil {
			return domain.CycleCount{}, 0, fmt.Errorf("verify cycle count location: %w", err)
		}
		if err := verifyLockedLocation(statuses, *in.LocationID, "locationId"); err != nil {
			return domain.CycleCount{}, 0, err
		}
	}

	now := s.now().UTC()
	saved, err := s.repo.InsertCycleCount(ctx, tx, domain.CycleCount{
		ID:              ccID,
		WorkspaceID:     workspaceID,
		LocationID:      in.LocationID,
		ABCScope:        scope,
		Status:          domain.CycleCountInProgress,
		StartedByUserID: principal.UserID,
		CreatedAt:       now,
	})
	if err != nil {
		return domain.CycleCount{}, 0, err
	}

	userID := principal.UserID
	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID: workspaceID,
		ActorUserID: &userID,
		EventType:   "cycle_count.started",
		EntityType:  "cycle_count",
		EntityID:    &entityID,
		Metadata: map[string]any{
			"abcScope": string(saved.ABCScope),
		},
		OccurredAt: now,
	}); err != nil {
		return domain.CycleCount{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "cycle_count", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.CycleCount{}, 0, fmt.Errorf("append cycle_count sync change: %w", err)
	}

	return saved, seq, nil
}

// Submit records counted quantities and generates atomic Kardex adjustments (human-only).
func (s *CycleCountService) Submit(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, cycleCountID uuid.UUID,
	in SubmitCycleCountInput,
) (domain.CycleCountWithLines, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.CycleCountWithLines{}, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.CycleCountWithLines{}, err
	}
	if s.movements == nil {
		return domain.CycleCountWithLines{}, errors.New("cycle count service is misconfigured: nil movement service")
	}

	var out domain.CycleCountWithLines
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		res, _, err := s.SubmitTx(ctx, tx, principal, workspaceID, cycleCountID, in, true)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return domain.CycleCountWithLines{}, err
	}
	return out, nil
}

type cycleCountReceiptPayload struct {
	OperationID uuid.UUID                  `json:"operationId"`
	Status      string                     `json:"status"`
	Cursor      *int64                     `json:"cursor,omitempty"`
	RequestHash string                     `json:"requestHash"`
	Result      domain.CycleCountWithLines `json:"result"`
}

// ComputeSubmitCycleCountRequestHash produces a canonical SHA-256 digest of a cycle count submission
// so REST and offline sync replays detect mismatched parameters for the same operationId.
func ComputeSubmitCycleCountRequestHash(cycleCountID uuid.UUID, in SubmitCycleCountInput) (string, error) {
	cleanReason, err := normalizeOptionalTrimmed(in.Reason)
	if err != nil {
		return "", err
	}
	type canonLine struct {
		ID            *uuid.UUID           `json:"id,omitempty"`
		ItemID        uuid.UUID            `json:"itemId"`
		LocationID    *uuid.UUID           `json:"locationId,omitempty"`
		CountedQty    int                  `json:"countedQty"`
		CaptureMethod domain.CaptureMethod `json:"captureMethod"`
	}
	lines := make([]canonLine, 0, len(in.Lines))
	for _, l := range in.Lines {
		cm := l.CaptureMethod
		if cm == "" {
			cm = domain.CaptureMethodManual
		}
		lines = append(lines, canonLine{
			ID:            l.ID,
			ItemID:        l.ItemID,
			LocationID:    l.LocationID,
			CountedQty:    l.CountedQty,
			CaptureMethod: cm,
		})
	}
	slices.SortFunc(lines, func(a, b canonLine) int {
		if c := bytes.Compare(a.ItemID[:], b.ItemID[:]); c != 0 {
			return c
		}
		var aLoc, bLoc uuid.UUID
		if a.LocationID != nil {
			aLoc = *a.LocationID
		}
		if b.LocationID != nil {
			bLoc = *b.LocationID
		}
		return bytes.Compare(aLoc[:], bLoc[:])
	})
	var headerABCScope *domain.ABCScope
	if in.HeaderABCScope != nil && *in.HeaderABCScope != domain.ABCScopeAll {
		s := *in.HeaderABCScope
		headerABCScope = &s
	}
	raw, err := json.Marshal(struct {
		CycleCountID     uuid.UUID        `json:"cycleCountId"`
		HeaderLocationID *uuid.UUID       `json:"headerLocationId,omitempty"`
		HeaderABCScope   *domain.ABCScope `json:"headerAbcScope,omitempty"`
		Reason           *string          `json:"reason,omitempty"`
		Lines            []canonLine      `json:"lines"`
	}{
		CycleCountID:     cycleCountID,
		HeaderLocationID: in.HeaderLocationID,
		HeaderABCScope:   headerABCScope,
		Reason:           cleanReason,
		Lines:            lines,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// SubmitTx submits cycle count lines inside a caller-supplied transaction, ordering locks strictly as
// items (id ASC) -> cycle_counts -> locations (id ASC) -> stock_balances (item_id, location_id) -> mag_sync_log.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
func (s *CycleCountService) SubmitTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, cycleCountID uuid.UUID,
	in SubmitCycleCountInput,
	manageReceipt bool,
) (domain.CycleCountWithLines, int64, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.CycleCountWithLines{}, 0, wsdomain.ErrForbidden
	}
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.CycleCountWithLines{}, 0, err
	}
	if s.movements == nil {
		return domain.CycleCountWithLines{}, 0, errors.New("cycle count service is misconfigured: nil movement service")
	}
	if tx == nil {
		return domain.CycleCountWithLines{}, 0, errors.New("cycle count transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(cycleCountID) {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: cycleCountId must be a valid UUIDv7", domain.ErrValidation)
	}
	if len(in.Lines) == 0 {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: at least one cycle count line is required", domain.ErrValidation)
	}
	if in.OperationID != nil && !domain.IsValidUUIDv7(*in.OperationID) {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: operationId must be a valid UUIDv7", domain.ErrValidation)
	}
	cleanReason, err := normalizeOptionalTrimmed(in.Reason)
	if err != nil {
		return domain.CycleCountWithLines{}, 0, err
	}
	if cleanReason != nil && (*cleanReason == "" || len(*cleanReason) > domain.MaxReasonBytes) {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: reason must be between 1 and %d bytes", domain.ErrValidation, domain.MaxReasonBytes)
	}
	if cleanReason == nil {
		defReason := "Cycle count adjustment"
		cleanReason = &defReason
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, useAccessReq); err != nil {
		return domain.CycleCountWithLines{}, 0, err
	}

	var reqHash string
	if in.OperationID != nil {
		reqHash, err = ComputeSubmitCycleCountRequestHash(cycleCountID, in)
		if err != nil {
			return domain.CycleCountWithLines{}, 0, err
		}
	}
	if manageReceipt && in.OperationID != nil {
		if err := s.repo.LockOperationIdempotency(ctx, tx, workspaceID, *in.OperationID); err != nil {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("lock operation idempotency: %w", err)
		}
		rec, recErr := s.repo.GetOperationReceipt(ctx, tx, workspaceID, *in.OperationID)
		if recErr == nil {
			if rec.Action != "SubmitCycleCount" || rec.Status != "applied" {
				return domain.CycleCountWithLines{}, 0, &domain.RuleError{Field: "operationId", Message: "operationId was already used for a different operation.", Unprocessable: true}
			}
			var stored cycleCountReceiptPayload
			if err := json.Unmarshal(rec.ResponseJSON, &stored); err != nil || stored.RequestHash != reqHash {
				return domain.CycleCountWithLines{}, 0, &domain.RuleError{Field: "operationId", Message: "operationId was already used with different cycle count parameters.", Unprocessable: true}
			}
			stored.Result.IdempotentReplay = true
			var replayCursor int64
			if stored.Cursor != nil {
				replayCursor = *stored.Cursor
			}
			return stored.Result, replayCursor, nil
		}
		if !errors.Is(recErr, pgx.ErrNoRows) {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("check operation receipt: %w", recErr)
		}
	}

	rawItemIDs := make([]uuid.UUID, len(in.Lines))
	for i, raw := range in.Lines {
		if !domain.IsValidUUIDv7(raw.ItemID) {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: lines[%d].itemId must be a valid UUIDv7", domain.ErrValidation, i)
		}
		rawItemIDs[i] = raw.ItemID
	}
	// Lock all referenced items upfront before locking cycle_counts / locations / sync log.
	itemsByID, err := s.repo.LockItemsForShare(ctx, tx, workspaceID, rawItemIDs)
	if err != nil {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("lock items for cycle count: %w", err)
	}
	for _, id := range rawItemIDs {
		it, exists := itemsByID[id]
		if !exists {
			return domain.CycleCountWithLines{}, 0, domain.ErrNotFound
		}
		if it.Status != domain.StatusActive {
			return domain.CycleCountWithLines{}, 0, &domain.RuleError{
				Field:         "itemId",
				Message:       "Cannot submit cycle count for an inactive item.",
				Unprocessable: true,
			}
		}
	}

	txCtx, collector, ownSync := WithDeferredSyncChanges(ctx)

	cc, err := s.repo.GetCycleCountForUpdate(ctx, tx, workspaceID, cycleCountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if !in.AutoCreate {
				return domain.CycleCountWithLines{}, 0, domain.ErrNotFound
			}
			cc, _, err = s.StartTx(txCtx, tx, principal, workspaceID, StartCycleCountInput{
				ID:         &cycleCountID,
				LocationID: in.HeaderLocationID,
				ABCScope:   in.HeaderABCScope,
			})
			if err != nil {
				return domain.CycleCountWithLines{}, 0, err
			}
			cc, err = s.repo.GetCycleCountForUpdate(ctx, tx, workspaceID, cycleCountID)
			if err != nil {
				return domain.CycleCountWithLines{}, 0, fmt.Errorf("relock auto-created cycle count: %w", err)
			}
		} else {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("lock cycle count: %w", err)
		}
	}
	if cc.Status != domain.CycleCountInProgress {
		return domain.CycleCountWithLines{}, 0, &domain.RuleError{
			Field:         "status",
			Message:       "Cycle count is already completed or cancelled.",
			Unprocessable: true,
		}
	}

	type resolvedLine struct {
		lineID        uuid.UUID
		itemID        uuid.UUID
		locationID    uuid.UUID
		countedQty    int
		captureMethod domain.CaptureMethod
	}
	type itemLocKey struct {
		itemID uuid.UUID
		locID  uuid.UUID
	}
	seenPairs := make(map[itemLocKey]struct{}, len(in.Lines))
	resolved := make([]resolvedLine, 0, len(in.Lines))

	for i, raw := range in.Lines {
		if !domain.IsValidUUIDv7(raw.ItemID) {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: lines[%d].itemId must be a valid UUIDv7", domain.ErrValidation, i)
		}
		var locID uuid.UUID
		if raw.LocationID != nil {
			if !domain.IsValidUUIDv7(*raw.LocationID) {
				return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: lines[%d].locationId must be a valid UUIDv7", domain.ErrValidation, i)
			}
			locID = *raw.LocationID
		} else if cc.LocationID != nil {
			locID = *cc.LocationID
		} else {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: lines[%d].locationId is required when cycle count has no locationId", domain.ErrValidation, i)
		}
		if cc.LocationID != nil && locID != *cc.LocationID {
			return domain.CycleCountWithLines{}, 0, &domain.RuleError{
				Field:         "lines.locationId",
				Message:       "Cycle count line locationId must match the cycle count locationId.",
				Unprocessable: true,
			}
		}
		if raw.CountedQty < 0 || raw.CountedQty > domain.MaxInt32Qty {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: lines[%d].countedQty must be between 0 and %d", domain.ErrValidation, i, domain.MaxInt32Qty)
		}
		cm := raw.CaptureMethod
		if cm == "" {
			cm = domain.CaptureMethodManual
		}
		if !cm.Valid() {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: lines[%d].captureMethod %q is unsupported", domain.ErrValidation, i, cm)
		}
		pair := itemLocKey{itemID: raw.ItemID, locID: locID}
		if _, dup := seenPairs[pair]; dup {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: duplicate (itemId, locationId) in cycle count lines", domain.ErrValidation)
		}
		seenPairs[pair] = struct{}{}

		var lineID uuid.UUID
		if raw.ID != nil {
			if !domain.IsValidUUIDv7(*raw.ID) {
				return domain.CycleCountWithLines{}, 0, fmt.Errorf("%w: lines[%d].id must be a valid UUIDv7", domain.ErrValidation, i)
			}
			lineID = *raw.ID
		} else {
			lineID, err = uuid.NewV7()
			if err != nil {
				return domain.CycleCountWithLines{}, 0, fmt.Errorf("generate cycle count line id: %w", err)
			}
		}
		resolved = append(resolved, resolvedLine{
			lineID:        lineID,
			itemID:        raw.ItemID,
			locationID:    locID,
			countedQty:    raw.CountedQty,
			captureMethod: cm,
		})
	}

	// Deterministic lock order (item_id ASC, location_id ASC) prevents concurrent deadlocks.
	// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
	slices.SortFunc(resolved, func(a, b resolvedLine) int {
		if c := bytes.Compare(a.itemID[:], b.itemID[:]); c != 0 {
			return c
		}
		return bytes.Compare(a.locationID[:], b.locationID[:])
	})

	// Collect and lock all distinct line locations upfront in deterministic ascending UUID order.
	allLocIDs := make([]uuid.UUID, 0, len(resolved))
	for _, line := range resolved {
		allLocIDs = append(allLocIDs, line.locationID)
	}
	lockedLocStatuses, err := s.repo.LockLocationsForShare(ctx, tx, workspaceID, allLocIDs)
	if err != nil {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("lock cycle count line locations: %w", err)
	}
	for _, locID := range allLocIDs {
		if err := verifyLockedLocation(lockedLocStatuses, locID, "locationId"); err != nil {
			return domain.CycleCountWithLines{}, 0, err
		}
	}

	now := s.now().UTC()
	savedLines := make([]domain.CycleCountLine, 0, len(resolved))
	movements := []domain.Movement{}

	for _, line := range resolved {
		item := itemsByID[line.itemID]

		balances, err := s.repo.EnsureAndLockStockBalances(ctx, tx, workspaceID, line.itemID, []uuid.UUID{line.locationID}, now)
		if err != nil {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("lock stock balance: %w", err)
		}
		systemQty := balances[line.locationID].QtyOnHand
		delta := line.countedQty - systemQty

		resolution := domain.CycleCountLineUnchanged
		if delta != 0 {
			if delta > 0 && item.ItemKind == domain.ItemKindExpirableConsumable {
				return domain.CycleCountWithLines{}, 0, domain.ErrBatchRequiredPositiveAdjustment
			}
			ccIDCopy := cc.ID
			movRes, _, err := s.movements.RecordTx(txCtx, tx, principal, workspaceID, RecordMovementInput{
				ItemID:        line.itemID,
				LocationID:    line.locationID,
				MovementKind:  domain.MovementCycleCountAdjustment,
				CaptureMethod: line.captureMethod,
				QtyDelta:      delta,
				Reason:        cleanReason,
				CycleCountID:  &ccIDCopy,
				OperationID:   in.OperationID,
				OccurredAt:    &now,
			}, false)
			if err != nil {
				return domain.CycleCountWithLines{}, 0, err
			}
			movements = append(movements, movRes.Movements...)
			resolution = domain.CycleCountLineAdjusted
		}

		savedLine, err := s.repo.InsertCycleCountLine(ctx, tx, domain.CycleCountLine{
			ID:                line.lineID,
			WorkspaceID:       workspaceID,
			CycleCountID:      cc.ID,
			ItemID:            line.itemID,
			LocationID:        line.locationID,
			SystemQtySnapshot: systemQty,
			CountedQty:        line.countedQty,
			Delta:             delta,
			Resolution:        resolution,
		})
		if err != nil {
			return domain.CycleCountWithLines{}, 0, err
		}
		savedLines = append(savedLines, savedLine)
	}

	completedCC, err := s.repo.CompleteCycleCount(ctx, tx, workspaceID, cc.ID, now)
	if err != nil {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("complete cycle count: %w", err)
	}

	userID := principal.UserID
	entityID := completedCC.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID: workspaceID,
		ActorUserID: &userID,
		EventType:   "cycle_count.submitted",
		EntityType:  "cycle_count",
		EntityID:    &entityID,
		Metadata: map[string]any{
			"lineCount":     len(savedLines),
			"movementCount": len(movements),
			"version":       completedCC.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	if _, err := emitSyncChange(txCtx, tx, s.repo, workspaceID, "inventory", "cycle_count", completedCC.ID, "upsert", completedCC, now); err != nil {
		return domain.CycleCountWithLines{}, 0, fmt.Errorf("append cycle_count sync change: %w", err)
	}
	var maxSeq int64
	if ownSync {
		var flushErr error
		maxSeq, flushErr = FlushDeferredSyncChanges(ctx, tx, s.repo, collector)
		if flushErr != nil {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("flush cycle count sync changes: %w", flushErr)
		}
	}

	result := domain.CycleCountWithLines{
		CycleCount: completedCC,
		Lines:      savedLines,
		Movements:  movements,
	}
	if manageReceipt && in.OperationID != nil {
		cursorCopy := maxSeq
		receiptBytes, err := json.Marshal(cycleCountReceiptPayload{
			OperationID: *in.OperationID,
			Status:      "applied",
			Cursor:      &cursorCopy,
			RequestHash: reqHash,
			Result:      result,
		})
		if err != nil {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("marshal cycle count receipt: %w", err)
		}
		if err := s.repo.InsertOperationReceipt(ctx, tx, workspaceID, *in.OperationID, "SubmitCycleCount", "applied", nil, receiptBytes, now); err != nil {
			return domain.CycleCountWithLines{}, 0, fmt.Errorf("insert cycle count receipt: %w", err)
		}
	}

	return result, maxSeq, nil
}
