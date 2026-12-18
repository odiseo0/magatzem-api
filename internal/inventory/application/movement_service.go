package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// RecordMovementInput holds parameters for recording an immutable Kardex movement.
type RecordMovementInput struct {
	ItemID           uuid.UUID
	LocationID       uuid.UUID
	TargetLocationID *uuid.UUID
	MovementKind     domain.MovementKind
	CaptureMethod    domain.CaptureMethod
	QtyDelta         int
	BatchID          *uuid.UUID
	BatchCode        *string
	ExpiresAt        *string
	NewAssetStatus   *domain.AssetStatus
	UnitCost         *string
	UnitSalePrice    *string
	Currency         *string
	Reason           *string
	RFIDTagID        *uuid.UUID
	RestockOrderID   *uuid.UUID
	CycleCountID     *uuid.UUID
	ScanSessionID    *uuid.UUID
	OperationID      *uuid.UUID
	OccurredAt       *time.Time
}

// ListItemMovementsInput configures paginated Kardex history queries for an item.
type ListItemMovementsInput struct {
	LocationID   *uuid.UUID
	MovementKind *domain.MovementKind
	BatchID      *uuid.UUID
	Page         int
	Limit        int
}

// ListItemMovementsResult carries paginated Kardex movements.
type ListItemMovementsResult struct {
	Items []domain.Movement
	Total int
	Page  int
	Limit int
}

// ListItemBatchesInput configures paginated batch queries for an item.
type ListItemBatchesInput struct {
	LocationID *uuid.UUID
	Status     *domain.BatchStatus
	Page       int
	Limit      int
}

// ListItemBatchesResult carries paginated batches with computed expiry bands.
type ListItemBatchesResult struct {
	Items []domain.Batch
	Total int
	Page  int
	Limit int
}

// MovementService coordinates transactional Kardex writes, deterministic FOR UPDATE locking,
// automatic FEFO allocation, batch quarantine/release, sync_change_log, and audit_events.
type MovementService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewMovementService constructs a MovementService.
func NewMovementService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *MovementService {
	return &MovementService{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *MovementService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Record executes a single-transaction Kardex movement with deterministic FOR UPDATE locking and FEFO.
func (s *MovementService) Record(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in RecordMovementInput,
) (domain.RecordMovementResult, error) {
	prep, err := s.prepareRecordMovement(principal, workspaceID, in)
	if err != nil {
		return domain.RecordMovementResult{}, err
	}

	var result domain.RecordMovementResult
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		res, _, err := s.execRecordMovementTx(ctx, tx, principal, workspaceID, in, prep, true)
		if err != nil {
			return err
		}
		result = res
		return nil
	})
	if err != nil {
		return domain.RecordMovementResult{}, err
	}
	return result, nil
}

// RecordTx executes a Kardex movement inside a caller-supplied transaction.
// When manageReceipt is false, the caller owns sync_operation_receipts idempotency locking and persistence.
func (s *MovementService) RecordTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in RecordMovementInput,
	manageReceipt bool,
) (domain.RecordMovementResult, int64, error) {
	if tx == nil {
		return domain.RecordMovementResult{}, 0, errors.New("movement transaction is nil")
	}
	prep, err := s.prepareRecordMovement(principal, workspaceID, in)
	if err != nil {
		return domain.RecordMovementResult{}, 0, err
	}
	return s.execRecordMovementTx(ctx, tx, principal, workspaceID, in, prep, manageReceipt)
}

type preparedMovement struct {
	requiredReq            wsdomain.AccessRequirement
	captureMethod          domain.CaptureMethod
	parsedExpiresAt        *time.Time
	normalizedExpiresAtStr *string
	normalizedBatchCode    *string
	normalizedReason       *string
	normalizedUnitCost     *string
	normalizedSalePrice    *string
	normalizedCurrency     *string
	actorUserID            *uuid.UUID
	integrationTokenID     *uuid.UUID
	now                    time.Time
	occurredAt             time.Time
	requestHash            string
}

func (s *MovementService) prepareRecordMovement(
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in RecordMovementInput,
) (preparedMovement, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return preparedMovement{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return preparedMovement{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(in.ItemID) {
		return preparedMovement{}, fmt.Errorf("%w: itemId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(in.LocationID) {
		return preparedMovement{}, fmt.Errorf("%w: locationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.OperationID != nil && !domain.IsValidUUIDv7(*in.OperationID) {
		return preparedMovement{}, fmt.Errorf("%w: operationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.RFIDTagID != nil && !domain.IsValidUUIDv7(*in.RFIDTagID) {
		return preparedMovement{}, fmt.Errorf("%w: rfidTagId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.RestockOrderID != nil && !domain.IsValidUUIDv7(*in.RestockOrderID) {
		return preparedMovement{}, fmt.Errorf("%w: restockOrderId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.CycleCountID != nil && !domain.IsValidUUIDv7(*in.CycleCountID) {
		return preparedMovement{}, fmt.Errorf("%w: cycleCountId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ScanSessionID != nil && !domain.IsValidUUIDv7(*in.ScanSessionID) {
		return preparedMovement{}, fmt.Errorf("%w: scanSessionId must be a valid UUIDv7", domain.ErrValidation)
	}

	requiredReq, err := movementAccessRequirement(in)
	if err != nil {
		return preparedMovement{}, err
	}

	captureMethod := in.CaptureMethod
	if captureMethod == "" {
		captureMethod = domain.CaptureMethodManual
	}
	if !captureMethod.Valid() {
		return preparedMovement{}, fmt.Errorf("%w: unsupported captureMethod %q", domain.ErrValidation, captureMethod)
	}

	var parsedExpiresAt *time.Time
	var normalizedExpiresAtStr *string
	if in.ExpiresAt != nil {
		d, err := domain.ParseCivilDate(*in.ExpiresAt)
		if err != nil {
			return preparedMovement{}, fmt.Errorf("%w: invalid expiresAt (%s)", domain.ErrValidation, strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "))
		}
		parsedExpiresAt = &d
		sDate := d.Format(time.DateOnly)
		normalizedExpiresAtStr = &sDate
	}

	normalizedBatchCode, err := normalizeOptionalTrimmed(in.BatchCode)
	if err != nil {
		return preparedMovement{}, err
	}
	normalizedReason, err := normalizeOptionalTrimmed(in.Reason)
	if err != nil {
		return preparedMovement{}, err
	}
	normalizedUnitCost, err := normalizeOptionalDecimal(in.UnitCost)
	if err != nil {
		return preparedMovement{}, err
	}
	normalizedSalePrice, err := normalizeOptionalDecimal(in.UnitSalePrice)
	if err != nil {
		return preparedMovement{}, err
	}
	normalizedCurrency, err := normalizeOptionalCurrency(in.Currency)
	if err != nil {
		return preparedMovement{}, err
	}

	if in.MovementKind == domain.MovementAssetStatusChange {
		if in.NewAssetStatus == nil || !in.NewAssetStatus.Valid() {
			return preparedMovement{}, fmt.Errorf("%w: newAssetStatus is required and must be valid for asset_status_change", domain.ErrValidation)
		}
	} else if in.NewAssetStatus != nil {
		return preparedMovement{}, fmt.Errorf("%w: newAssetStatus is only allowed for asset_status_change", domain.ErrValidation)
	}

	// Fail-fast on item-kind-independent movement invariants before opening a DB transaction.
	if err := validateMovementPreTx(in, captureMethod, normalizedBatchCode, parsedExpiresAt, normalizedUnitCost, normalizedSalePrice, normalizedCurrency, normalizedReason); err != nil {
		return preparedMovement{}, err
	}

	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return preparedMovement{}, err
	}

	now := s.now().UTC()
	occurredAt := now
	if in.OccurredAt != nil {
		if in.OccurredAt.IsZero() {
			return preparedMovement{}, fmt.Errorf("%w: occurredAt must be non-zero", domain.ErrValidation)
		}
		occurredAt = in.OccurredAt.UTC()
	}

	var requestHash string
	if in.OperationID != nil {
		requestHash, err = computeMovementRequestHash(in, captureMethod, normalizedBatchCode, normalizedExpiresAtStr, normalizedUnitCost, normalizedSalePrice, normalizedCurrency, normalizedReason)
		if err != nil {
			return preparedMovement{}, fmt.Errorf("hash movement request: %w", err)
		}
	}

	return preparedMovement{
		requiredReq:            requiredReq,
		captureMethod:          captureMethod,
		parsedExpiresAt:        parsedExpiresAt,
		normalizedExpiresAtStr: normalizedExpiresAtStr,
		normalizedBatchCode:    normalizedBatchCode,
		normalizedReason:    normalizedReason,
		normalizedUnitCost:  normalizedUnitCost,
		normalizedSalePrice: normalizedSalePrice,
		normalizedCurrency:  normalizedCurrency,
		actorUserID:         actorUserID,
		integrationTokenID:  integrationTokenID,
		now:                 now,
		occurredAt:          occurredAt,
		requestHash:         requestHash,
	}, nil
}

func (s *MovementService) execRecordMovementTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in RecordMovementInput,
	prep preparedMovement,
	manageReceipt bool,
) (domain.RecordMovementResult, int64, error) {
	requiredReq := prep.requiredReq
	captureMethod := prep.captureMethod
	parsedExpiresAt := prep.parsedExpiresAt
	normalizedExpiresAtStr := prep.normalizedExpiresAtStr
	normalizedBatchCode := prep.normalizedBatchCode
	normalizedReason := prep.normalizedReason
	normalizedUnitCost := prep.normalizedUnitCost
	normalizedSalePrice := prep.normalizedSalePrice
	normalizedCurrency := prep.normalizedCurrency
	actorUserID := prep.actorUserID
	integrationTokenID := prep.integrationTokenID
	now := prep.now
	occurredAt := prep.occurredAt
	requestHash := prep.requestHash

	wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, requiredReq)
	if err != nil {
		return domain.RecordMovementResult{}, 0, err
	}
	localToday, err := domain.LocalToday(now, wsCtx.TimeZone)
	if err != nil {
		return domain.RecordMovementResult{}, 0, err
	}

	if manageReceipt && in.OperationID != nil {
		if err := s.repo.LockOperationIdempotency(ctx, tx, workspaceID, *in.OperationID); err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("lock operation idempotency: %w", err)
		}
		rec, recErr := s.repo.GetOperationReceipt(ctx, tx, workspaceID, *in.OperationID)
		if recErr == nil {
			if rec.Action != "RecordMovement" || rec.Status != "applied" {
				return domain.RecordMovementResult{}, 0, &domain.RuleError{Field: "operationId", Message: "operationId was already used for a different operation.", Unprocessable: true}
			}
			var stored operationReceiptPayload
			if err := json.Unmarshal(rec.ResponseJSON, &stored); err != nil || stored.RequestHash != requestHash {
				return domain.RecordMovementResult{}, 0, &domain.RuleError{Field: "operationId", Message: "operationId was already used with different movement parameters.", Unprocessable: true}
			}
			stored.Result.IdempotentReplay = true
			var replayCursor int64
			if stored.Cursor != nil {
				replayCursor = *stored.Cursor
			}
			return stored.Result, replayCursor, nil
		}
		if !errors.Is(recErr, pgx.ErrNoRows) {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("check operation receipt: %w", recErr)
		}
	}

	var item domain.Item
	if in.MovementKind == domain.MovementAssetStatusChange {
		item, err = s.repo.GetItemForUpdate(ctx, tx, workspaceID, in.ItemID)
	} else {
		item, err = s.repo.GetItemForShare(ctx, tx, workspaceID, in.ItemID)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.RecordMovementResult{}, 0, domain.ErrNotFound
		}
		return domain.RecordMovementResult{}, 0, fmt.Errorf("load item: %w", err)
	}
	if item.Status != domain.StatusActive {
		return domain.RecordMovementResult{}, 0, &domain.RuleError{Field: "itemId", Message: "Cannot record movement on an inactive item.", Unprocessable: true}
	}

	if err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:         item.ItemKind,
		MovementKind:     in.MovementKind,
		CaptureMethod:    captureMethod,
		LocationID:       in.LocationID,
		TargetLocationID: in.TargetLocationID,
		QtyDelta:         in.QtyDelta,
		BatchID:          in.BatchID,
		BatchCode:        normalizedBatchCode,
		ExpiresAt:        parsedExpiresAt,
		UnitCost:         normalizedUnitCost,
		UnitSalePrice:    normalizedSalePrice,
		Currency:         normalizedCurrency,
		Reason:           normalizedReason,
	}); err != nil {
		return domain.RecordMovementResult{}, 0, err
	}
	if item.ItemKind == domain.ItemKindExpirableConsumable && in.MovementKind == domain.MovementWasteExpired && in.BatchID == nil {
		return domain.RecordMovementResult{}, 0, fmt.Errorf("%w: batchId is required for waste_expired on expirable_consumable items", domain.ErrValidation)
	}

	locCheckIDs := []uuid.UUID{in.LocationID}
	if in.TargetLocationID != nil {
		locCheckIDs = append(locCheckIDs, *in.TargetLocationID)
	}
	locStatuses, err := s.repo.LockLocationsForShare(ctx, tx, workspaceID, locCheckIDs)
	if err != nil {
		return domain.RecordMovementResult{}, 0, fmt.Errorf("lock locations: %w", err)
	}
	if err := verifyLockedLocation(locStatuses, in.LocationID, "locationId"); err != nil {
		return domain.RecordMovementResult{}, 0, err
	}
	if in.TargetLocationID != nil {
		if err := verifyLockedLocation(locStatuses, *in.TargetLocationID, "targetLocationId"); err != nil {
			return domain.RecordMovementResult{}, 0, err
		}
	}
	if in.RFIDTagID != nil {
		tag, err := s.repo.GetRFIDTagBinding(ctx, tx, workspaceID, *in.RFIDTagID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.RecordMovementResult{}, 0, &domain.RuleError{Field: "rfidTagId", Message: "rfidTagId does not exist in workspace.", Unprocessable: true}
			}
			return domain.RecordMovementResult{}, 0, fmt.Errorf("verify rfidTagId: %w", err)
		}
		if tag.Status != "active" {
			return domain.RecordMovementResult{}, 0, &domain.RuleError{Field: "rfidTagId", Message: "rfidTagId must be active.", Unprocessable: true}
		}
		if tag.TargetType == "location" || tag.ItemID == nil || *tag.ItemID != item.ID {
			return domain.RecordMovementResult{}, 0, &domain.RuleError{Field: "rfidTagId", Message: "rfidTagId does not belong to the movement item.", Unprocessable: true}
		}
		if tag.BatchID != nil && (in.BatchID == nil || *in.BatchID != *tag.BatchID) {
			return domain.RecordMovementResult{}, 0, &domain.RuleError{Field: "rfidTagId", Message: "rfidTagId batch does not match movement batchId.", Unprocessable: true}
		}
	}

	locIDs := []uuid.UUID{in.LocationID}
	if in.TargetLocationID != nil {
		locIDs = append(locIDs, *in.TargetLocationID)
	}
	balances, err := s.repo.EnsureAndLockStockBalances(ctx, tx, workspaceID, item.ID, locIDs, now)
	if err != nil {
		return domain.RecordMovementResult{}, 0, fmt.Errorf("lock stock balances: %w", err)
	}

	baseTemplate := domain.Movement{
		WorkspaceID:        workspaceID,
		ItemID:             item.ID,
		LocationID:         in.LocationID,
		MovementKind:       in.MovementKind,
		CaptureMethod:      captureMethod,
		UnitCost:           normalizedUnitCost,
		UnitSalePrice:      normalizedSalePrice,
		Currency:           normalizedCurrency,
		Reason:             normalizedReason,
		RFIDTagID:          in.RFIDTagID,
		RestockOrderID:     in.RestockOrderID,
		CycleCountID:       in.CycleCountID,
		ScanSessionID:      in.ScanSessionID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		OperationID:        in.OperationID,
		OccurredAt:         occurredAt,
		CreatedAt:          now,
	}

	var updatedBalances []domain.StockBalance
	var touchedBatches []domain.Batch
	var movements []domain.Movement
	var updatedItem *domain.Item

	switch {
	case in.MovementKind == domain.MovementAssetStatusChange:
		bal := balances[in.LocationID]
		savedItem, err := s.repo.UpdateItemAssetStatus(ctx, tx, workspaceID, item.ID, *in.NewAssetStatus, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("update item asset_status: %w", err)
		}
		updatedItem = &savedItem

		mov := baseTemplate
		mov.ID, err = uuid.NewV7()
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("generate movement id: %w", err)
		}
		mov.QtyDelta = 0
		mov.QtyBefore = bal.QtyOnHand
		mov.QtyAfter = bal.QtyOnHand
		savedMov, err := s.repo.InsertMovement(ctx, tx, mov)
		if err != nil {
			return domain.RecordMovementResult{}, 0, err
		}
		movements = append(movements, savedMov)
		updatedBalances = append(updatedBalances, bal)

	case in.MovementKind == domain.MovementTransferOut:
		srcBal := balances[in.LocationID]
		dstBal := balances[*in.TargetLocationID]
		transferQty := -in.QtyDelta
		if srcBal.QtyOnHand < transferQty {
			return domain.RecordMovementResult{}, 0, &domain.InsufficientStockError{
				ItemID:         &item.ID,
				LocationID:     &in.LocationID,
				AvailableQty:   srcBal.QtyOnHand,
				RequestedDelta: in.QtyDelta,
			}
		}
		if transferQty > domain.MaxInt32Qty-dstBal.QtyOnHand {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("%w: destination stock balance exceeds 32-bit integer limit", domain.ErrValidation)
		}

		if item.ItemKind == domain.ItemKindExpirableConsumable {
			allocs, batchByID, err := s.resolveOutflowBatches(ctx, tx, workspaceID, item.ID, in.LocationID, in.MovementKind, in.BatchID, transferQty, localToday)
			if err != nil {
				return domain.RecordMovementResult{}, 0, err
			}
			runningSrc := srcBal.QtyOnHand
			runningDst := dstBal.QtyOnHand
			for _, alloc := range allocs {
				srcBatch := batchByID[alloc.BatchID]
				nextSrcQty := alloc.QtyAfter
				nextSrcStatus := domain.BatchStatusActive
				if nextSrcQty == 0 {
					nextSrcStatus = domain.BatchStatusDepleted
				}
				savedSrcBatch, err := s.repo.UpdateBatchQuantityAndStatus(ctx, tx, workspaceID, srcBatch.ID, nextSrcQty, nextSrcStatus, nil, true, now)
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("update source batch: %w", err)
				}
				attachExpiryBand(&savedSrcBatch, localToday)
				touchedBatches = append(touchedBatches, savedSrcBatch)

				dstBatch, inserted, err := s.repo.EnsureAndLockBatchByNaturalKey(ctx, tx, workspaceID, item.ID, *in.TargetLocationID, srcBatch.BatchCode, srcBatch.ExpiresAt, now)
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("ensure destination batch: %w", err)
				}
				if dstBatch.Status == domain.BatchStatusQuarantined {
					return domain.RecordMovementResult{}, 0, domain.ErrQuarantinedBatchBlocked
				}
				if alloc.Qty > domain.MaxInt32Qty-dstBatch.QtyRemaining {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("%w: destination batch quantity exceeds 32-bit integer limit", domain.ErrValidation)
				}
				savedDstBatch, err := s.repo.UpdateBatchQuantityAndStatus(ctx, tx, workspaceID, dstBatch.ID, dstBatch.QtyRemaining+alloc.Qty, domain.BatchStatusActive, nil, !inserted, now)
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("update destination batch: %w", err)
				}
				attachExpiryBand(&savedDstBatch, localToday)
				touchedBatches = append(touchedBatches, savedDstBatch)

				outMov := baseTemplate
				outMov.ID, err = uuid.NewV7()
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("generate transfer_out movement id: %w", err)
				}
				outMov.LocationID = in.LocationID
				outMov.TargetLocationID = in.TargetLocationID
				outMov.BatchID = &savedSrcBatch.ID
				outMov.MovementKind = domain.MovementTransferOut
				outMov.QtyDelta = -alloc.Qty
				outMov.QtyBefore = runningSrc
				outMov.QtyAfter = runningSrc - alloc.Qty
				runningSrc = outMov.QtyAfter
				savedOut, err := s.repo.InsertMovement(ctx, tx, outMov)
				if err != nil {
					return domain.RecordMovementResult{}, 0, err
				}
				movements = append(movements, savedOut)

				inMov := baseTemplate
				inMov.ID, err = uuid.NewV7()
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("generate transfer_in movement id: %w", err)
				}
				srcLocCopy := in.LocationID
				inMov.LocationID = *in.TargetLocationID
				inMov.TargetLocationID = &srcLocCopy
				inMov.BatchID = &savedDstBatch.ID
				inMov.MovementKind = domain.MovementTransferIn
				inMov.QtyDelta = alloc.Qty
				inMov.QtyBefore = runningDst
				inMov.QtyAfter = runningDst + alloc.Qty
				runningDst = inMov.QtyAfter
				savedIn, err := s.repo.InsertMovement(ctx, tx, inMov)
				if err != nil {
					return domain.RecordMovementResult{}, 0, err
				}
				movements = append(movements, savedIn)
			}
		} else {
			outMov := baseTemplate
			outMov.ID, err = uuid.NewV7()
			if err != nil {
				return domain.RecordMovementResult{}, 0, fmt.Errorf("generate transfer_out movement id: %w", err)
			}
			outMov.LocationID = in.LocationID
			outMov.TargetLocationID = in.TargetLocationID
			outMov.MovementKind = domain.MovementTransferOut
			outMov.QtyDelta = -transferQty
			outMov.QtyBefore = srcBal.QtyOnHand
			outMov.QtyAfter = srcBal.QtyOnHand - transferQty
			savedOut, err := s.repo.InsertMovement(ctx, tx, outMov)
			if err != nil {
				return domain.RecordMovementResult{}, 0, err
			}
			movements = append(movements, savedOut)

			inMov := baseTemplate
			inMov.ID, err = uuid.NewV7()
			if err != nil {
				return domain.RecordMovementResult{}, 0, fmt.Errorf("generate transfer_in movement id: %w", err)
			}
			srcLocCopy := in.LocationID
			inMov.LocationID = *in.TargetLocationID
			inMov.TargetLocationID = &srcLocCopy
			inMov.MovementKind = domain.MovementTransferIn
			inMov.QtyDelta = transferQty
			inMov.QtyBefore = dstBal.QtyOnHand
			inMov.QtyAfter = dstBal.QtyOnHand + transferQty
			savedIn, err := s.repo.InsertMovement(ctx, tx, inMov)
			if err != nil {
				return domain.RecordMovementResult{}, 0, err
			}
			movements = append(movements, savedIn)
		}

		savedSrcBal, err := s.repo.UpdateStockBalance(ctx, tx, workspaceID, item.ID, in.LocationID, srcBal.QtyOnHand-transferQty, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("update source stock balance: %w", err)
		}
		savedDstBal, err := s.repo.UpdateStockBalance(ctx, tx, workspaceID, item.ID, *in.TargetLocationID, dstBal.QtyOnHand+transferQty, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("update destination stock balance: %w", err)
		}
		updatedBalances = append(updatedBalances, savedSrcBal, savedDstBal)

	case in.QtyDelta > 0:
		bal := balances[in.LocationID]
		if in.QtyDelta > domain.MaxInt32Qty-bal.QtyOnHand {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("%w: stock balance exceeds 32-bit integer limit", domain.ErrValidation)
		}
		var batchID *uuid.UUID
		if item.ItemKind == domain.ItemKindExpirableConsumable {
			var targetBatch domain.Batch
			var inserted bool
			if in.BatchID != nil {
				targetBatch, err = s.repo.GetBatchByItemLocForUpdate(ctx, tx, workspaceID, item.ID, in.LocationID, *in.BatchID)
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return domain.RecordMovementResult{}, 0, domain.ErrNotFound
					}
					return domain.RecordMovementResult{}, 0, fmt.Errorf("lock batch: %w", err)
				}
				if targetBatch.Status == domain.BatchStatusQuarantined {
					return domain.RecordMovementResult{}, 0, domain.ErrQuarantinedBatchBlocked
				}
				expDate, parseErr := domain.ParseCivilDate(targetBatch.ExpiresAt)
				if parseErr != nil {
					return domain.RecordMovementResult{}, 0, parseErr
				}
				if expDate.Before(localToday) {
					return domain.RecordMovementResult{}, 0, domain.ErrExpiredBatchBlocked
				}
			} else {
				if parsedExpiresAt.Before(localToday) {
					return domain.RecordMovementResult{}, 0, domain.ErrExpiredBatchBlocked
				}
				targetBatch, inserted, err = s.repo.EnsureAndLockBatchByNaturalKey(ctx, tx, workspaceID, item.ID, in.LocationID, *normalizedBatchCode, *normalizedExpiresAtStr, now)
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("ensure batch: %w", err)
				}
				if targetBatch.Status == domain.BatchStatusQuarantined {
					return domain.RecordMovementResult{}, 0, domain.ErrQuarantinedBatchBlocked
				}
			}
			if in.QtyDelta > domain.MaxInt32Qty-targetBatch.QtyRemaining {
				return domain.RecordMovementResult{}, 0, fmt.Errorf("%w: batch quantity exceeds 32-bit integer limit", domain.ErrValidation)
			}
			savedBatch, err := s.repo.UpdateBatchQuantityAndStatus(ctx, tx, workspaceID, targetBatch.ID, targetBatch.QtyRemaining+in.QtyDelta, domain.BatchStatusActive, nil, !inserted, now)
			if err != nil {
				return domain.RecordMovementResult{}, 0, fmt.Errorf("update batch: %w", err)
			}
			attachExpiryBand(&savedBatch, localToday)
			touchedBatches = append(touchedBatches, savedBatch)
			bID := savedBatch.ID
			batchID = &bID
		}

		savedBal, err := s.repo.UpdateStockBalance(ctx, tx, workspaceID, item.ID, in.LocationID, bal.QtyOnHand+in.QtyDelta, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("update stock balance: %w", err)
		}
		updatedBalances = append(updatedBalances, savedBal)

		mov := baseTemplate
		mov.ID, err = uuid.NewV7()
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("generate movement id: %w", err)
		}
		mov.BatchID = batchID
		mov.QtyDelta = in.QtyDelta
		mov.QtyBefore = bal.QtyOnHand
		mov.QtyAfter = bal.QtyOnHand + in.QtyDelta
		savedMov, err := s.repo.InsertMovement(ctx, tx, mov)
		if err != nil {
			return domain.RecordMovementResult{}, 0, err
		}
		movements = append(movements, savedMov)

	default:
		// Negative delta (outflows and negative cycle_count_adjustment).
		bal := balances[in.LocationID]
		requestedQty := -in.QtyDelta
		if bal.QtyOnHand < requestedQty {
			return domain.RecordMovementResult{}, 0, &domain.InsufficientStockError{
				ItemID:         &item.ID,
				LocationID:     &in.LocationID,
				AvailableQty:   bal.QtyOnHand,
				RequestedDelta: in.QtyDelta,
			}
		}

		if item.ItemKind == domain.ItemKindExpirableConsumable {
			allocs, batchByID, err := s.resolveOutflowBatches(ctx, tx, workspaceID, item.ID, in.LocationID, in.MovementKind, in.BatchID, requestedQty, localToday)
			if err != nil {
				return domain.RecordMovementResult{}, 0, err
			}
			runningBal := bal.QtyOnHand
			for _, alloc := range allocs {
				srcBatch := batchByID[alloc.BatchID]
				nextQty := alloc.QtyAfter
				nextStatus := srcBatch.Status
				nextReason := srcBatch.QuarantineReason
				if nextQty == 0 {
					nextStatus = domain.BatchStatusDepleted
					nextReason = nil
				} else if nextStatus != domain.BatchStatusQuarantined {
					nextStatus = domain.BatchStatusActive
					nextReason = nil
				}
				savedBatch, err := s.repo.UpdateBatchQuantityAndStatus(ctx, tx, workspaceID, srcBatch.ID, nextQty, nextStatus, nextReason, true, now)
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("update batch: %w", err)
				}
				attachExpiryBand(&savedBatch, localToday)
				touchedBatches = append(touchedBatches, savedBatch)

				mov := baseTemplate
				mov.ID, err = uuid.NewV7()
				if err != nil {
					return domain.RecordMovementResult{}, 0, fmt.Errorf("generate movement id: %w", err)
				}
				bID := savedBatch.ID
				mov.BatchID = &bID
				mov.QtyDelta = -alloc.Qty
				mov.QtyBefore = runningBal
				mov.QtyAfter = runningBal - alloc.Qty
				runningBal = mov.QtyAfter
				savedMov, err := s.repo.InsertMovement(ctx, tx, mov)
				if err != nil {
					return domain.RecordMovementResult{}, 0, err
				}
				movements = append(movements, savedMov)
			}
		} else {
			mov := baseTemplate
			mov.ID, err = uuid.NewV7()
			if err != nil {
				return domain.RecordMovementResult{}, 0, fmt.Errorf("generate movement id: %w", err)
			}
			mov.QtyDelta = -requestedQty
			mov.QtyBefore = bal.QtyOnHand
			mov.QtyAfter = bal.QtyOnHand - requestedQty
			savedMov, err := s.repo.InsertMovement(ctx, tx, mov)
			if err != nil {
				return domain.RecordMovementResult{}, 0, err
			}
			movements = append(movements, savedMov)
		}

		savedBal, err := s.repo.UpdateStockBalance(ctx, tx, workspaceID, item.ID, in.LocationID, bal.QtyOnHand-requestedQty, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("update stock balance: %w", err)
		}
		updatedBalances = append(updatedBalances, savedBal)
	}

	meta := map[string]any{
		"itemId":        item.ID.String(),
		"locationId":    in.LocationID.String(),
		"movementKind":  string(in.MovementKind),
		"captureMethod": string(captureMethod),
		"qtyDelta":      in.QtyDelta,
		"movementCount": len(movements),
	}
	if in.TargetLocationID != nil {
		meta["targetLocationId"] = in.TargetLocationID.String()
	}
	if in.RestockOrderID != nil {
		meta["restockOrderId"] = in.RestockOrderID.String()
	}
	if in.CycleCountID != nil {
		meta["cycleCountId"] = in.CycleCountID.String()
	}
	if in.ScanSessionID != nil {
		meta["scanSessionId"] = in.ScanSessionID.String()
	}
	if in.OperationID != nil {
		meta["operationId"] = in.OperationID.String()
	}
	primaryMovID := movements[0].ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "movement.recorded",
		EntityType:         "inventory_movement",
		EntityID:           &primaryMovID,
		Metadata:           meta,
		OccurredAt:         now,
	}); err != nil {
		return domain.RecordMovementResult{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	// Emit sync_change_log inside the same transaction (or defer to outer orchestrator collector).
	var maxSeq int64
	for _, sb := range updatedBalances {
		seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "stock_balance", item.ID, "upsert", sb, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("append stock_balance sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	for _, b := range touchedBatches {
		syncBatch := b
		syncBatch.ExpiryBand = ""
		seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "batch", syncBatch.ID, "upsert", syncBatch, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("append batch sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	if updatedItem != nil {
		seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "item", updatedItem.ID, "upsert", *updatedItem, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("append item sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	for _, m := range movements {
		seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "inventory_movement", m.ID, "upsert", m, now)
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("append movement sync change: %w", err)
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}

	result := domain.RecordMovementResult{
		Movements:     movements,
		StockBalances: updatedBalances,
		Batches:       touchedBatches,
		Item:          updatedItem,
		RequestHash:   requestHash,
	}
	if manageReceipt && in.OperationID != nil {
		cursorCopy := maxSeq
		receiptBytes, err := json.Marshal(operationReceiptPayload{
			OperationID: *in.OperationID,
			Status:      "applied",
			Cursor:      &cursorCopy,
			RequestHash: requestHash,
			Result:      result,
		})
		if err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("marshal operation receipt: %w", err)
		}
		if err := s.repo.InsertOperationReceipt(ctx, tx, workspaceID, *in.OperationID, "RecordMovement", "applied", nil, receiptBytes, now); err != nil {
			return domain.RecordMovementResult{}, 0, fmt.Errorf("insert operation receipt: %w", err)
		}
	}
	return result, maxSeq, nil
}

// ListItemMovements returns paginated Kardex history for itemID inside a repeatable-read snapshot.
func (s *MovementService) ListItemMovements(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in ListItemMovementsInput,
) (ListItemMovementsResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return ListItemMovementsResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return ListItemMovementsResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(itemID) {
		return ListItemMovementsResult{}, fmt.Errorf("%w: itemId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.LocationID != nil && !domain.IsValidUUIDv7(*in.LocationID) {
		return ListItemMovementsResult{}, fmt.Errorf("%w: locationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.BatchID != nil && !domain.IsValidUUIDv7(*in.BatchID) {
		return ListItemMovementsResult{}, fmt.Errorf("%w: batchId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.MovementKind != nil && !in.MovementKind.Valid() {
		return ListItemMovementsResult{}, fmt.Errorf("%w: unsupported movementKind %q", domain.ErrValidation, *in.MovementKind)
	}

	page, limit, offset, err := normalizePagination(in.Page, in.Limit)
	if err != nil {
		return ListItemMovementsResult{}, err
	}

	filter := repository.MovementFilter{
		LocationID:   in.LocationID,
		MovementKind: in.MovementKind,
		BatchID:      in.BatchID,
	}

	var result ListItemMovementsResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		if _, err := s.repo.GetItemByID(ctx, tx, workspaceID, itemID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("load item: %w", err)
		}
		items, total, err := s.repo.ListItemMovements(ctx, tx, workspaceID, itemID, filter, limit, offset)
		if err != nil {
			return fmt.Errorf("list item movements: %w", err)
		}
		result = ListItemMovementsResult{
			Items: items,
			Total: total,
			Page:  page,
			Limit: limit,
		}
		return nil
	})
	if err != nil {
		return ListItemMovementsResult{}, err
	}
	return result, nil
}

// ListItemBatches returns paginated FEFO-ordered batches for itemID with computed ExpiryBand.
func (s *MovementService) ListItemBatches(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, itemID uuid.UUID,
	in ListItemBatchesInput,
) (ListItemBatchesResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return ListItemBatchesResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return ListItemBatchesResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(itemID) {
		return ListItemBatchesResult{}, fmt.Errorf("%w: itemId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.LocationID != nil && !domain.IsValidUUIDv7(*in.LocationID) {
		return ListItemBatchesResult{}, fmt.Errorf("%w: locationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.Status != nil && !in.Status.Valid() {
		return ListItemBatchesResult{}, fmt.Errorf("%w: unsupported status %q", domain.ErrValidation, *in.Status)
	}

	page, limit, offset, err := normalizePagination(in.Page, in.Limit)
	if err != nil {
		return ListItemBatchesResult{}, err
	}

	filter := repository.BatchFilter{
		LocationID: in.LocationID,
		Status:     in.Status,
	}

	now := s.now().UTC()
	var result ListItemBatchesResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq)
		if err != nil {
			return err
		}
		localToday, err := domain.LocalToday(now, wsCtx.TimeZone)
		if err != nil {
			return err
		}
		if _, err := s.repo.GetItemByID(ctx, tx, workspaceID, itemID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("load item: %w", err)
		}
		batches, total, err := s.repo.ListItemBatches(ctx, tx, workspaceID, itemID, filter, true, limit, offset)
		if err != nil {
			return fmt.Errorf("list item batches: %w", err)
		}
		for i := range batches {
			attachExpiryBand(&batches[i], localToday)
		}
		result = ListItemBatchesResult{
			Items: batches,
			Total: total,
			Page:  page,
			Limit: limit,
		}
		return nil
	})
	if err != nil {
		return ListItemBatchesResult{}, err
	}
	return result, nil
}

func (s *MovementService) resolveOutflowBatches(
	ctx context.Context,
	tx db.DBTX,
	workspaceID, itemID, locationID uuid.UUID,
	kind domain.MovementKind,
	explicitBatchID *uuid.UUID,
	requestedQty int,
	localToday time.Time,
) ([]domain.FEFOAllocation, map[uuid.UUID]domain.Batch, error) {
	if explicitBatchID != nil {
		b, err := s.repo.GetBatchByItemLocForUpdate(ctx, tx, workspaceID, itemID, locationID, *explicitBatchID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, nil, domain.ErrNotFound
			}
			return nil, nil, fmt.Errorf("lock explicit batch: %w", err)
		}
		if kind == domain.MovementWasteExpired {
			if b.Status == domain.BatchStatusDepleted || b.QtyRemaining < requestedQty {
				avail := b.QtyRemaining
				if b.Status == domain.BatchStatusDepleted || avail < 0 {
					avail = 0
				}
				return nil, nil, &domain.InsufficientStockError{
					ItemID:         &itemID,
					LocationID:     &locationID,
					AvailableQty:   avail,
					RequestedDelta: -requestedQty,
				}
			}
		} else {
			expDate, err := domain.ParseCivilDate(b.ExpiresAt)
			if err != nil {
				return nil, nil, err
			}
			err = domain.ValidateExplicitBatchForOutflow(domain.FEFOBatch{
				ID:           b.ID,
				ExpiresAt:    expDate,
				QtyRemaining: b.QtyRemaining,
				Status:       b.Status,
			}, requestedQty, localToday)
			if err != nil {
				var stockErr *domain.InsufficientStockError
				if errors.As(err, &stockErr) {
					stockErr.ItemID = &itemID
					stockErr.LocationID = &locationID
				}
				return nil, nil, err
			}
		}
		return []domain.FEFOAllocation{{
			BatchID:   b.ID,
			Qty:       requestedQty,
			QtyBefore: b.QtyRemaining,
			QtyAfter:  b.QtyRemaining - requestedQty,
		}}, map[uuid.UUID]domain.Batch{b.ID: b}, nil
	}

	locked, err := s.repo.LockEligibleFEFOBatches(ctx, tx, workspaceID, itemID, locationID, localToday.Format(time.DateOnly))
	if err != nil {
		return nil, nil, fmt.Errorf("lock eligible FEFO batches: %w", err)
	}
	candidates := make([]domain.FEFOBatch, 0, len(locked))
	batchByID := make(map[uuid.UUID]domain.Batch, len(locked))
	for _, b := range locked {
		expDate, err := domain.ParseCivilDate(b.ExpiresAt)
		if err != nil {
			return nil, nil, err
		}
		candidates = append(candidates, domain.FEFOBatch{
			ID:           b.ID,
			ExpiresAt:    expDate,
			QtyRemaining: b.QtyRemaining,
			Status:       b.Status,
		})
		batchByID[b.ID] = b
	}
	allocs, err := domain.AllocateFEFO(candidates, requestedQty, localToday)
	if err != nil {
		var stockErr *domain.InsufficientStockError
		if errors.As(err, &stockErr) {
			stockErr.ItemID = &itemID
			stockErr.LocationID = &locationID
		}
		return nil, nil, err
	}
	return allocs, batchByID, nil
}

type operationReceiptPayload struct {
	OperationID uuid.UUID                   `json:"operationId"`
	Status      string                      `json:"status"`
	Cursor      *int64                      `json:"cursor,omitempty"`
	RequestHash string                      `json:"requestHash"`
	Result      domain.RecordMovementResult `json:"result"`
}

func validateMovementPreTx(
	in RecordMovementInput,
	captureMethod domain.CaptureMethod,
	batchCode *string,
	expiresAt *time.Time,
	unitCost, unitSalePrice, currency, reason *string,
) error {
	if err := in.MovementKind.ValidateDelta(in.QtyDelta); err != nil {
		return err
	}
	if !captureMethod.Valid() {
		return fmt.Errorf("%w: unsupported captureMethod %q", domain.ErrValidation, captureMethod)
	}
	if in.MovementKind.IsTransfer() {
		if in.TargetLocationID == nil || !domain.IsValidUUIDv7(*in.TargetLocationID) {
			return fmt.Errorf("%w: targetLocationId must be a valid UUIDv7 for transfers", domain.ErrValidation)
		}
		if *in.TargetLocationID == in.LocationID {
			return fmt.Errorf("%w: targetLocationId must differ from locationId", domain.ErrValidation)
		}
	} else if in.TargetLocationID != nil {
		return fmt.Errorf("%w: targetLocationId is only allowed for transfer movements", domain.ErrValidation)
	}

	hasBatchRef := in.BatchID != nil
	hasNewBatch := batchCode != nil || expiresAt != nil
	if hasBatchRef && hasNewBatch {
		return fmt.Errorf("%w: batchId cannot be combined with batchCode or expiresAt", domain.ErrValidation)
	}
	if in.BatchID != nil && !domain.IsValidUUIDv7(*in.BatchID) {
		return fmt.Errorf("%w: batchId must be a valid UUIDv7", domain.ErrValidation)
	}
	if (batchCode == nil) != (expiresAt == nil) {
		return fmt.Errorf("%w: batchCode and expiresAt must be provided together", domain.ErrValidation)
	}
	if batchCode != nil && (*batchCode == "" || len(*batchCode) > domain.MaxCodeBytes) {
		return fmt.Errorf("%w: batchCode must be between 1 and %d bytes", domain.ErrValidation, domain.MaxCodeBytes)
	}
	if err := domain.ValidateMoneyCurrencyPair([]*string{unitCost, unitSalePrice}, currency); err != nil {
		return err
	}
	if reason != nil && (*reason == "" || len(*reason) > domain.MaxReasonBytes) {
		return fmt.Errorf("%w: reason must be between 1 and %d bytes when provided", domain.ErrValidation, domain.MaxReasonBytes)
	}
	return nil
}

// ComputeMovementRequestHash produces the canonical SHA-256 hash of a movement's operational parameters
// so idempotency checks across POST /v1/movements and POST /v1/sync/operations match identically.
func ComputeMovementRequestHash(in RecordMovementInput) (string, error) {
	captureMethod := in.CaptureMethod
	if captureMethod == "" {
		captureMethod = domain.CaptureMethodManual
	}
	if !captureMethod.Valid() {
		return "", fmt.Errorf("%w: unsupported captureMethod %q", domain.ErrValidation, captureMethod)
	}
	var normalizedExpiresAtStr *string
	if in.ExpiresAt != nil {
		d, err := domain.ParseCivilDate(*in.ExpiresAt)
		if err != nil {
			return "", fmt.Errorf("%w: invalid expiresAt (%s)", domain.ErrValidation, strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "))
		}
		sDate := d.Format(time.DateOnly)
		normalizedExpiresAtStr = &sDate
	}
	normalizedBatchCode, err := normalizeOptionalTrimmed(in.BatchCode)
	if err != nil {
		return "", err
	}
	normalizedReason, err := normalizeOptionalTrimmed(in.Reason)
	if err != nil {
		return "", err
	}
	normalizedUnitCost, err := normalizeOptionalDecimal(in.UnitCost)
	if err != nil {
		return "", err
	}
	normalizedSalePrice, err := normalizeOptionalDecimal(in.UnitSalePrice)
	if err != nil {
		return "", err
	}
	normalizedCurrency, err := normalizeOptionalCurrency(in.Currency)
	if err != nil {
		return "", err
	}
	return computeMovementRequestHash(in, captureMethod, normalizedBatchCode, normalizedExpiresAtStr, normalizedUnitCost, normalizedSalePrice, normalizedCurrency, normalizedReason)
}

func computeMovementRequestHash(
	in RecordMovementInput,
	captureMethod domain.CaptureMethod,
	batchCode, expiresAt, unitCost, unitSalePrice, currency, reason *string,
) (string, error) {
	payload := struct {
		ItemID           uuid.UUID            `json:"itemId"`
		LocationID       uuid.UUID            `json:"locationId"`
		TargetLocationID *uuid.UUID           `json:"targetLocationId,omitempty"`
		MovementKind     domain.MovementKind  `json:"movementKind"`
		CaptureMethod    domain.CaptureMethod `json:"captureMethod"`
		QtyDelta         int                  `json:"qtyDelta"`
		BatchID          *uuid.UUID           `json:"batchId,omitempty"`
		BatchCode        *string              `json:"batchCode,omitempty"`
		ExpiresAt        *string              `json:"expiresAt,omitempty"`
		NewAssetStatus   *domain.AssetStatus  `json:"newAssetStatus,omitempty"`
		UnitCost         *string              `json:"unitCost,omitempty"`
		UnitSalePrice    *string              `json:"unitSalePrice,omitempty"`
		Currency         *string              `json:"currency,omitempty"`
		Reason           *string              `json:"reason,omitempty"`
		RFIDTagID        *uuid.UUID           `json:"rfidTagId,omitempty"`
		RestockOrderID   *uuid.UUID           `json:"restockOrderId,omitempty"`
		CycleCountID     *uuid.UUID           `json:"cycleCountId,omitempty"`
		ScanSessionID    *uuid.UUID           `json:"scanSessionId,omitempty"`
	}{
		ItemID:           in.ItemID,
		LocationID:       in.LocationID,
		TargetLocationID: in.TargetLocationID,
		MovementKind:     in.MovementKind,
		CaptureMethod:    captureMethod,
		QtyDelta:         in.QtyDelta,
		BatchID:          in.BatchID,
		BatchCode:        batchCode,
		ExpiresAt:        expiresAt,
		NewAssetStatus:   in.NewAssetStatus,
		UnitCost:         unitCost,
		UnitSalePrice:    unitSalePrice,
		Currency:         currency,
		Reason:           reason,
		RFIDTagID:        in.RFIDTagID,
		RestockOrderID:   in.RestockOrderID,
		CycleCountID:     in.CycleCountID,
		ScanSessionID:    in.ScanSessionID,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func verifyLockedLocation(statuses map[uuid.UUID]domain.RecordStatus, locationID uuid.UUID, field string) error {
	status, ok := statuses[locationID]
	if !ok {
		return domain.ErrNotFound
	}
	if status != domain.StatusActive {
		return &domain.RuleError{Field: field, Message: field + " is inactive.", Unprocessable: true}
	}
	return nil
}

func movementAccessRequirement(in RecordMovementInput) (wsdomain.AccessRequirement, error) {
	if in.ScanSessionID != nil {
		// External RFID scan sessions permit human inventory_use or integration scope rfid:ingest,
		// while rejecting direct transfer_in or unknown movement kinds.
		if in.MovementKind == domain.MovementTransferIn {
			return wsdomain.AccessRequirement{}, fmt.Errorf("%w: transfer_in cannot be recorded directly; use transfer_out with targetLocationId", domain.ErrValidation)
		}
		if !in.MovementKind.Valid() {
			return wsdomain.AccessRequirement{}, fmt.Errorf("%w: unsupported movementKind %q", domain.ErrValidation, in.MovementKind)
		}
		return wsdomain.AccessRequirement{
			AnyOf: []wsdomain.AccessRequirement{
				useAccessReq,
				{IntegrationScope: wsdomain.ScopeRFIDIngest},
			},
		}, nil
	}
	if in.CycleCountID != nil && in.MovementKind == domain.MovementCycleCountAdjustment {
		return useAccessReq, nil
	}
	switch in.MovementKind {
	case domain.MovementPurchaseIn, domain.MovementUsageOut, domain.MovementSaleOut,
		domain.MovementTransferOut, domain.MovementReturnIn:
		return useAccessReq, nil
	case domain.MovementWasteExpired, domain.MovementWasteDamaged, domain.MovementShrinkage,
		domain.MovementCycleCountAdjustment, domain.MovementAssetStatusChange:
		return manageAccessReq, nil
	case domain.MovementTransferIn:
		return wsdomain.AccessRequirement{}, fmt.Errorf("%w: transfer_in cannot be recorded directly; use transfer_out with targetLocationId", domain.ErrValidation)
	default:
		return wsdomain.AccessRequirement{}, fmt.Errorf("%w: unsupported movementKind %q", domain.ErrValidation, in.MovementKind)
	}
}

func attachExpiryBand(b *domain.Batch, localToday time.Time) {
	if b == nil {
		return
	}
	if expDate, err := domain.ParseCivilDate(b.ExpiresAt); err == nil {
		b.ExpiryBand = domain.ClassifyExpiryBand(expDate, localToday)
	}
}

func normalizeOptionalTrimmed(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	s, err := domain.SanitizeText(*raw)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func normalizeOptionalDecimal(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	canon, _, err := domain.ParseDecimalAmount(*raw)
	if err != nil {
		return nil, err
	}
	return &canon, nil
}

func normalizeOptionalCurrency(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	c, err := domain.ValidateCurrency(*raw)
	if err != nil {
		return nil, err
	}
	return &c, nil
}
