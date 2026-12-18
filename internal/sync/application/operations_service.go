package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/sync/domain"
	syncrepo "github.com/odiseo0/magatzem-api/internal/sync/repository"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// SyncBatchAccessRequirement enforces active workspace membership for humans (even when granular
// permissions have been reduced) and requires at least one write inventory scope for integration tokens.
// Individual operations enforce their exact RBAC permission/scope inside each transaction.
var SyncBatchAccessRequirement = wsdomain.AccessRequirement{
	AnyOf: []wsdomain.AccessRequirement{
		{HumanPermission: "", IntegrationScope: wsdomain.ScopeInventoryUse},
		{HumanPermission: "", IntegrationScope: wsdomain.ScopeInventoryManage},
	},
}

var (
	useAccessReq = wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryUse,
		IntegrationScope: wsdomain.ScopeInventoryUse,
	}
	manageAccessReq = wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryManage,
		IntegrationScope: wsdomain.ScopeInventoryManage,
	}
	useOrManageAccessReq = wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{useAccessReq, manageAccessReq},
	}
)

// ReceiptRepository manages idempotent operation receipts inside caller transactions.
type ReceiptRepository interface {
	LockOperationIdempotency(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID) error
	GetOperationReceipt(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID) (syncrepo.StoredOperationReceipt, error)
	InsertOperationReceipt(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID, action, status string, errorCode *string, responseJSON []byte, createdAt time.Time) error
}

// LocationMutator defines transactional location use cases consumed by sync.
type LocationMutator interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.CreateLocationInput) (invdomain.Location, int64, error)
	UpdateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, locationID uuid.UUID, in invapp.UpdateLocationInput) (invdomain.Location, int64, error)
}

// SupplierMutator defines transactional supplier use cases consumed by sync.
type SupplierMutator interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.CreateSupplierInput) (invdomain.Supplier, int64, error)
	UpdateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, supplierID uuid.UUID, in invapp.UpdateSupplierInput) (invdomain.Supplier, int64, error)
}

// ItemMutator defines transactional item and UOM use cases consumed by sync.
type ItemMutator interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.CreateItemInput) (invdomain.ItemWithUOMs, int64, error)
	UpdateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, itemID uuid.UUID, in invapp.UpdateItemInput) (invdomain.ItemWithUOMs, int64, error)
	UpsertItemUOMTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, itemID uuid.UUID, in invapp.UpsertItemUOMInput) (invdomain.ItemUOM, int64, error)
}

// MovementMutator defines transactional Kardex and batch quarantine use cases consumed by sync.
type MovementMutator interface {
	RecordTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.RecordMovementInput, manageReceipt bool) (invdomain.RecordMovementResult, int64, error)
	QuarantineBatchTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, batchID uuid.UUID, in invapp.QuarantineBatchInput) (invdomain.Batch, int64, error)
	ReleaseBatchTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, batchID uuid.UUID, in invapp.ReleaseBatchInput) (invdomain.Batch, int64, error)
}

// ProcessOperationsInput carries an ordered client batch of offline operations.
type ProcessOperationsInput struct {
	DeviceID   string
	Operations []domain.OperationEnvelope
}

// OperationsService processes ordered offline-first mutation batches with idempotent receipts.
type OperationsService struct {
	pool       *pgxpool.Pool
	receipts   ReceiptRepository
	authorizer WorkspaceAuthorizer
	locations  LocationMutator
	suppliers  SupplierMutator
	items      ItemMutator
	movements  MovementMutator
	now        func() time.Time
}

// NewOperationsService constructs an OperationsService.
func NewOperationsService(
	pool *pgxpool.Pool,
	receipts ReceiptRepository,
	authorizer WorkspaceAuthorizer,
	locations LocationMutator,
	suppliers SupplierMutator,
	items ItemMutator,
	movements MovementMutator,
) *OperationsService {
	return &OperationsService{
		pool:       pool,
		receipts:   receipts,
		authorizer: authorizer,
		locations:  locations,
		suppliers:  suppliers,
		items:      items,
		movements:  movements,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *OperationsService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

type storedSyncReceipt struct {
	domain.OperationReceipt
	DeviceID    string                          `json:"deviceId,omitempty"`
	RequestHash string                          `json:"requestHash,omitempty"`
	Result      *invdomain.RecordMovementResult `json:"result,omitempty"`
}

// Process executes operations in order, committing each accepted or classified receipt
// atomically with its sync_operation_receipts row so replays and partial batch failures stay consistent.
func (s *OperationsService) Process(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in ProcessOperationsInput,
) (domain.SyncOperationsResult, error) {
	if s.pool == nil || s.receipts == nil || s.authorizer == nil ||
		s.locations == nil || s.suppliers == nil || s.items == nil || s.movements == nil {
		return domain.SyncOperationsResult{}, errors.New("sync operations service is misconfigured: nil dependency")
	}
	if !invdomain.IsValidUUIDv7(workspaceID) {
		return domain.SyncOperationsResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	ops := make([]domain.OperationEnvelope, len(in.Operations))
	copy(ops, in.Operations)
	cleanDevice, err := domain.ValidateOperationsBatch(in.DeviceID, ops)
	if err != nil {
		return domain.SyncOperationsResult{}, err
	}

	results := make([]domain.OperationReceipt, 0, len(ops))
	for _, op := range ops {
		receipt, err := s.processSingle(ctx, principal, workspaceID, cleanDevice, op)
		if err != nil {
			return domain.SyncOperationsResult{}, err
		}
		results = append(results, receipt)
	}
	return domain.SyncOperationsResult{Results: results}, nil
}

func (s *OperationsService) processSingle(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	deviceID string,
	op domain.OperationEnvelope,
) (domain.OperationReceipt, error) {
	now := s.now().UTC()
	var receipt domain.OperationReceipt

	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, SyncBatchAccessRequirement); err != nil {
			return err
		}

		// Authorize the operation before reading/returning stored receipts or writing rejected rows
		// so unauthorized callers cannot probe or leak stored receipts nor pollute sync_operation_receipts.
		actionReq := requiredAccessForOperation(op)
		if _, authErr := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, actionReq); authErr != nil {
			if errors.Is(authErr, wsdomain.ErrForbidden) {
				code := "FORBIDDEN_PERMISSION"
				receipt = domain.OperationReceipt{
					OperationID: op.OperationID,
					Status:      domain.ReceiptRejected,
					ErrorCode:   &code,
					Message:     "Insufficient permissions for workspace.",
				}
				return nil
			}
			return authErr
		}

		if err := s.receipts.LockOperationIdempotency(ctx, tx, workspaceID, op.OperationID); err != nil {
			return fmt.Errorf("lock operation idempotency: %w", err)
		}

		canonHash, err := canonicalPayloadHash(op.Action, op.Payload)
		if err != nil {
			return err
		}

		existing, recErr := s.receipts.GetOperationReceipt(ctx, tx, workspaceID, op.OperationID)
		if recErr == nil {
			if existing.Action != op.Action {
				code := "VALIDATION_ERROR"
				receipt = domain.OperationReceipt{
					OperationID: op.OperationID,
					Status:      domain.ReceiptRejected,
					ErrorCode:   &code,
					Message:     "operationId was already used for a different action.",
					Details:     map[string]any{"field": "operationId"},
				}
				return nil
			}
			var stored storedSyncReceipt
			if err := json.Unmarshal(existing.ResponseJSON, &stored); err != nil || stored.Status == "" {
				return errors.New("stored operation receipt is malformed")
			}
			matches, matchErr := verifyReplayRequestHash(op, existing.Status, stored.RequestHash, canonHash)
			if matchErr != nil {
				return matchErr
			}
			if !matches {
				code := "VALIDATION_ERROR"
				receipt = domain.OperationReceipt{
					OperationID: op.OperationID,
					Status:      domain.ReceiptRejected,
					ErrorCode:   &code,
					Message:     "operationId was already used with different parameters.",
					Details:     map[string]any{"field": "operationId"},
				}
				return nil
			}
			receipt = normalizeDecodedReceipt(op.OperationID, existing, stored.OperationReceipt)
			return nil
		}
		if !errors.Is(recErr, pgx.ErrNoRows) {
			return fmt.Errorf("check operation receipt: %w", recErr)
		}

		if domain.IsOnlineOnlyAction(op.Action) {
			code := "VALIDATION_ERROR"
			rec := domain.OperationReceipt{
				OperationID: op.OperationID,
				Status:      domain.ReceiptRejected,
				ErrorCode:   &code,
				Message:     fmt.Sprintf("Action %s is online-only and cannot be submitted via /v1/sync/operations.", op.Action),
				Details:     map[string]any{"field": "action"},
			}
			return s.persistReceipt(ctx, tx, workspaceID, op.OperationID, op.Action, storedSyncReceipt{
				OperationReceipt: rec,
				DeviceID:         deviceID,
				RequestHash:      canonHash,
			}, now, &receipt)
		}

		if !domain.IsSupportedPhase1Action(op.Action) {
			code := "VALIDATION_ERROR"
			rec := domain.OperationReceipt{
				OperationID: op.OperationID,
				Status:      domain.ReceiptRejected,
				ErrorCode:   &code,
				Message:     fmt.Sprintf("Unsupported sync action %q.", op.Action),
				Details:     map[string]any{"field": "action"},
			}
			return s.persistReceipt(ctx, tx, workspaceID, op.OperationID, op.Action, storedSyncReceipt{
				OperationReceipt: rec,
				DeviceID:         deviceID,
				RequestHash:      canonHash,
			}, now, &receipt)
		}

		// Protect the outer receipt transaction with a SQL SAVEPOINT so classified conflicts
		// or constraint errors undo any partial SQL writes without aborting receipt insertion.
		// Source: https://www.postgresql.org/docs/16/sql-savepoint.html
		if _, err := tx.Exec(ctx, "SAVEPOINT sp_sync_op"); err != nil {
			return fmt.Errorf("create sync savepoint: %w", err)
		}

		cursor, movResult, execErr := s.dispatchTx(ctx, tx, principal, workspaceID, op)
		if execErr == nil {
			if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT sp_sync_op"); err != nil {
				return fmt.Errorf("release sync savepoint: %w", err)
			}
			cursorCopy := cursor
			stored := storedSyncReceipt{
				OperationReceipt: domain.OperationReceipt{
					OperationID: op.OperationID,
					Status:      domain.ReceiptApplied,
					Cursor:      &cursorCopy,
				},
				DeviceID:    deviceID,
				RequestHash: canonHash,
			}
			if movResult != nil {
				stored.RequestHash = movResult.RequestHash
				stored.Result = movResult
			}
			return s.persistReceipt(ctx, tx, workspaceID, op.OperationID, op.Action, stored, now, &receipt)
		}

		classified, ok := classifySyncError(op.OperationID, execErr)
		if !ok {
			return execErr
		}
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_sync_op"); rbErr != nil {
			return fmt.Errorf("rollback sync savepoint: %w", rbErr)
		}
		if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT sp_sync_op"); relErr != nil {
			return fmt.Errorf("release rolled-back sync savepoint: %w", relErr)
		}
		return s.persistReceipt(ctx, tx, workspaceID, op.OperationID, op.Action, storedSyncReceipt{
			OperationReceipt: classified,
			DeviceID:         deviceID,
			RequestHash:      canonHash,
		}, now, &receipt)
	})
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	return receipt, nil
}

func (s *OperationsService) persistReceipt(
	ctx context.Context,
	tx db.DBTX,
	workspaceID, operationID uuid.UUID,
	action string,
	stored storedSyncReceipt,
	now time.Time,
	out *domain.OperationReceipt,
) error {
	raw, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("marshal sync operation receipt: %w", err)
	}
	if err := s.receipts.InsertOperationReceipt(
		ctx,
		tx,
		workspaceID,
		operationID,
		action,
		string(stored.Status),
		stored.ErrorCode,
		raw,
		now,
	); err != nil {
		return fmt.Errorf("insert sync operation receipt: %w", err)
	}
	*out = stored.OperationReceipt
	return nil
}

func normalizeDecodedReceipt(opID uuid.UUID, existing syncrepo.StoredOperationReceipt, rec domain.OperationReceipt) domain.OperationReceipt {
	if rec.OperationID == uuid.Nil {
		rec.OperationID = opID
	}
	if rec.ErrorCode == nil && existing.ErrorCode != nil {
		ec := *existing.ErrorCode
		rec.ErrorCode = &ec
	}
	return rec
}

func requiredAccessForOperation(op domain.OperationEnvelope) wsdomain.AccessRequirement {
	switch op.Action {
	case domain.ActionCreateLocation, domain.ActionUpdateLocation,
		domain.ActionCreateSupplier, domain.ActionUpdateSupplier,
		domain.ActionCreateItem, domain.ActionUpdateItem, domain.ActionUpsertItemUom,
		domain.ActionQuarantineBatch, domain.ActionReleaseBatch:
		return manageAccessReq
	case domain.ActionRecordMovement:
		var peek struct {
			MovementKind invdomain.MovementKind `json:"movementKind"`
		}
		if err := json.Unmarshal(op.Payload, &peek); err == nil {
			switch peek.MovementKind {
			case invdomain.MovementPurchaseIn, invdomain.MovementUsageOut, invdomain.MovementSaleOut,
				invdomain.MovementTransferOut, invdomain.MovementReturnIn:
				return useAccessReq
			case invdomain.MovementWasteExpired, invdomain.MovementWasteDamaged, invdomain.MovementShrinkage,
				invdomain.MovementCycleCountAdjustment, invdomain.MovementAssetStatusChange:
				return manageAccessReq
			}
		}
		return useOrManageAccessReq
	default:
		return useOrManageAccessReq
	}
}

func canonicalPayloadHash(action string, rawPayload []byte) (string, error) {
	trimmed := bytes.TrimSpace(rawPayload)
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return "", fmt.Errorf("%w: invalid operation payload syntax", domain.ErrValidation)
	}
	canon, err := json.Marshal(struct {
		Action  string `json:"action"`
		Payload any    `json:"payload"`
	}{
		Action:  action,
		Payload: parsed,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:]), nil
}

func verifyReplayRequestHash(op domain.OperationEnvelope, existingStatus, storedHash, canonHash string) (bool, error) {
	if storedHash == "" {
		return false, nil
	}
	if op.Action == domain.ActionRecordMovement && existingStatus == string(domain.ReceiptApplied) {
		var p syncRecordMovementPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return false, nil
		}
		if p.OperationID != nil && *p.OperationID != op.OperationID {
			return false, nil
		}
		incomingHash, err := invapp.ComputeMovementRequestHash(toRecordMovementInput(op, p))
		if err != nil {
			return false, nil
		}
		return incomingHash == storedHash, nil
	}
	return canonHash == storedHash, nil
}

func toRecordMovementInput(op domain.OperationEnvelope, p syncRecordMovementPayload) invapp.RecordMovementInput {
	occurredAt := p.OccurredAt
	if occurredAt == nil {
		occurredAt = op.OccurredAt
	}
	opID := op.OperationID
	return invapp.RecordMovementInput{
		ItemID:           p.ItemID,
		LocationID:       p.LocationID,
		TargetLocationID: p.TargetLocationID,
		MovementKind:     p.MovementKind,
		CaptureMethod:    p.CaptureMethod,
		QtyDelta:         p.QtyDelta,
		BatchID:          p.BatchID,
		BatchCode:        p.BatchCode,
		ExpiresAt:        p.ExpiresAt,
		NewAssetStatus:   p.NewAssetStatus,
		UnitCost:         p.UnitCost,
		UnitSalePrice:    p.UnitSalePrice,
		Currency:         p.Currency,
		Reason:           p.Reason,
		RFIDTagID:        p.RFIDTagID,
		OperationID:      &opID,
		OccurredAt:       occurredAt,
	}
}

func (s *OperationsService) dispatchTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	op domain.OperationEnvelope,
) (int64, *invdomain.RecordMovementResult, error) {
	switch op.Action {
	case domain.ActionCreateLocation:
		var p syncCreateLocationPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		_, seq, err := s.locations.CreateTx(ctx, tx, principal, workspaceID, invapp.CreateLocationInput{
			ID:           p.ID,
			ParentID:     p.ParentID,
			Name:         p.Name,
			Code:         p.Code,
			LocationType: p.LocationType,
			LocationRole: p.LocationRole,
			QRToken:      p.QRToken,
			RFIDEPC:      p.RFIDEPC,
			MapX:         p.MapX,
			MapY:         p.MapY,
			Status:       p.Status,
		})
		return seq, nil, err

	case domain.ActionUpdateLocation:
		var p syncUpdateLocationPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		if !invdomain.IsValidUUIDv7(p.LocationID) {
			return 0, nil, &invdomain.RuleError{Field: "locationId", Message: "locationId must be a valid UUIDv7."}
		}
		if p.ExpectedVersion == nil || *p.ExpectedVersion < 1 {
			return 0, nil, &invdomain.RuleError{Field: "expectedVersion", Message: "expectedVersion is required and must be >= 1."}
		}
		_, seq, err := s.locations.UpdateTx(ctx, tx, principal, workspaceID, p.LocationID, invapp.UpdateLocationInput{
			ExpectedVersion: *p.ExpectedVersion,
			ParentID:        p.ParentID.toInv(),
			Name:            p.Name.toInv(),
			Code:            p.Code.toInv(),
			LocationType:    p.LocationType.toInv(),
			LocationRole:    p.LocationRole.toInv(),
			QRToken:         p.QRToken.toInv(),
			RFIDEPC:         p.RFIDEPC.toInv(),
			MapX:            p.MapX.toInv(),
			MapY:            p.MapY.toInv(),
			Status:          p.Status.toInv(),
		})
		return seq, nil, err

	case domain.ActionCreateSupplier:
		var p syncCreateSupplierPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		_, seq, err := s.suppliers.CreateTx(ctx, tx, principal, workspaceID, invapp.CreateSupplierInput{
			ID:              p.ID,
			Name:            p.Name,
			PhoneCode:       p.PhoneCode,
			Phone:           p.Phone,
			Email:           p.Email,
			AvgLeadTimeDays: p.AvgLeadTimeDays,
			Notes:           p.Notes,
			Status:          p.Status,
		})
		return seq, nil, err

	case domain.ActionUpdateSupplier:
		var p syncUpdateSupplierPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		if !invdomain.IsValidUUIDv7(p.SupplierID) {
			return 0, nil, &invdomain.RuleError{Field: "supplierId", Message: "supplierId must be a valid UUIDv7."}
		}
		if p.ExpectedVersion == nil || *p.ExpectedVersion < 1 {
			return 0, nil, &invdomain.RuleError{Field: "expectedVersion", Message: "expectedVersion is required and must be >= 1."}
		}
		_, seq, err := s.suppliers.UpdateTx(ctx, tx, principal, workspaceID, p.SupplierID, invapp.UpdateSupplierInput{
			ExpectedVersion: *p.ExpectedVersion,
			Name:            p.Name.toInv(),
			PhoneCode:       p.PhoneCode.toInv(),
			Phone:           p.Phone.toInv(),
			Email:           p.Email.toInv(),
			AvgLeadTimeDays: p.AvgLeadTimeDays.toInv(),
			Notes:           p.Notes.toInv(),
			Status:          p.Status.toInv(),
		})
		return seq, nil, err

	case domain.ActionCreateItem:
		var p syncCreateItemPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		_, seq, err := s.items.CreateTx(ctx, tx, principal, workspaceID, invapp.CreateItemInput{
			ID:                  p.ID,
			SKU:                 p.SKU,
			Barcode:             p.Barcode,
			QRToken:             p.QRToken,
			Name:                p.Name,
			PhotoMediaID:        p.PhotoMediaID,
			TemplateItemCode:    p.TemplateItemCode,
			ItemKind:            p.ItemKind,
			Category:            p.Category,
			CustomAttributes:    p.CustomAttributes,
			BaseUnit:            p.BaseUnit,
			PackSizeNote:        p.PackSizeNote,
			MinStock:            p.MinStock,
			ParLevel:            p.ParLevel,
			SafetyStockDays:     p.SafetyStockDays,
			OrderingCost:        p.OrderingCost,
			HoldingCostAnnual:   p.HoldingCostAnnual,
			PreferredSupplierID: p.PreferredSupplierID,
			DefaultLocationID:   p.DefaultLocationID,
			AssetStatus:         p.AssetStatus,
			MaintenanceNotes:    p.MaintenanceNotes,
			NextMaintenanceDate: p.NextMaintenanceDate,
			LastUnitCost:        p.LastUnitCost,
			LastSalePrice:       p.LastSalePrice,
			Currency:            p.Currency,
			Notes:               p.Notes,
			Status:              p.Status,
			UOMs:                toSyncUOMInputs(p.UOMs),
		})
		return seq, nil, err

	case domain.ActionUpdateItem:
		var p syncUpdateItemPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		if !invdomain.IsValidUUIDv7(p.ItemID) {
			return 0, nil, &invdomain.RuleError{Field: "itemId", Message: "itemId must be a valid UUIDv7."}
		}
		if p.ExpectedVersion == nil || *p.ExpectedVersion < 1 {
			return 0, nil, &invdomain.RuleError{Field: "expectedVersion", Message: "expectedVersion is required and must be >= 1."}
		}
		var uomsOpt invdomain.Optional[[]invapp.ItemUOMWriteInput]
		if p.UOMs.Set {
			uomsOpt.Set = true
			if p.UOMs.Value != nil {
				converted := toSyncUOMInputs(*p.UOMs.Value)
				uomsOpt.Value = &converted
			}
		}
		_, seq, err := s.items.UpdateTx(ctx, tx, principal, workspaceID, p.ItemID, invapp.UpdateItemInput{
			ExpectedVersion:     *p.ExpectedVersion,
			SKU:                 p.SKU.toInv(),
			Barcode:             p.Barcode.toInv(),
			QRToken:             p.QRToken.toInv(),
			Name:                p.Name.toInv(),
			PhotoMediaID:        p.PhotoMediaID.toInv(),
			TemplateItemCode:    p.TemplateItemCode.toInv(),
			ItemKind:            p.ItemKind.toInv(),
			Category:            p.Category.toInv(),
			CustomAttributes:    p.CustomAttributes.toInv(),
			BaseUnit:            p.BaseUnit.toInv(),
			PackSizeNote:        p.PackSizeNote.toInv(),
			MinStock:            p.MinStock.toInv(),
			ParLevel:            p.ParLevel.toInv(),
			SafetyStockDays:     p.SafetyStockDays.toInv(),
			OrderingCost:        p.OrderingCost.toInv(),
			HoldingCostAnnual:   p.HoldingCostAnnual.toInv(),
			PreferredSupplierID: p.PreferredSupplierID.toInv(),
			DefaultLocationID:   p.DefaultLocationID.toInv(),
			AssetStatus:         p.AssetStatus.toInv(),
			MaintenanceNotes:    p.MaintenanceNotes.toInv(),
			NextMaintenanceDate: p.NextMaintenanceDate.toInv(),
			LastUnitCost:        p.LastUnitCost.toInv(),
			LastSalePrice:       p.LastSalePrice.toInv(),
			Currency:            p.Currency.toInv(),
			Notes:               p.Notes.toInv(),
			Status:              p.Status.toInv(),
			UOMs:                uomsOpt,
		})
		return seq, nil, err

	case domain.ActionUpsertItemUom:
		var p syncUpsertItemUOMPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		if !invdomain.IsValidUUIDv7(p.ItemID) {
			return 0, nil, &invdomain.RuleError{Field: "itemId", Message: "itemId must be a valid UUIDv7."}
		}
		_, seq, err := s.items.UpsertItemUOMTx(ctx, tx, principal, workspaceID, p.ItemID, invapp.UpsertItemUOMInput{
			ID:              p.ID,
			ExpectedVersion: p.ExpectedVersion,
			UOMCode:         p.UOMCode,
			UOMLabel:        p.UOMLabel,
			FactorToBase:    p.FactorToBase,
			Barcode:         p.Barcode,
			UsageRole:       p.UsageRole,
		})
		return seq, nil, err

	case domain.ActionRecordMovement:
		var p syncRecordMovementPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		if p.OperationID != nil && *p.OperationID != op.OperationID {
			return 0, nil, &invdomain.RuleError{Field: "operationId", Message: "payload.operationId must match envelope operationId."}
		}
		res, seq, err := s.movements.RecordTx(ctx, tx, principal, workspaceID, toRecordMovementInput(op, p), false)
		if err != nil {
			return 0, nil, err
		}
		return seq, &res, nil

	case domain.ActionQuarantineBatch:
		var p syncQuarantineBatchPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		if !invdomain.IsValidUUIDv7(p.BatchID) {
			return 0, nil, &invdomain.RuleError{Field: "batchId", Message: "batchId must be a valid UUIDv7."}
		}
		if p.ExpectedVersion == nil || *p.ExpectedVersion < 1 {
			return 0, nil, &invdomain.RuleError{Field: "expectedVersion", Message: "expectedVersion is required and must be >= 1."}
		}
		_, seq, err := s.movements.QuarantineBatchTx(ctx, tx, principal, workspaceID, p.BatchID, invapp.QuarantineBatchInput{
			ExpectedVersion:  *p.ExpectedVersion,
			QuarantineReason: p.QuarantineReason,
		})
		return seq, nil, err

	case domain.ActionReleaseBatch:
		var p syncReleaseBatchPayload
		if err := decodeStrictJSONObject(op.Payload, &p); err != nil {
			return 0, nil, err
		}
		if !invdomain.IsValidUUIDv7(p.BatchID) {
			return 0, nil, &invdomain.RuleError{Field: "batchId", Message: "batchId must be a valid UUIDv7."}
		}
		if p.ExpectedVersion == nil || *p.ExpectedVersion < 1 {
			return 0, nil, &invdomain.RuleError{Field: "expectedVersion", Message: "expectedVersion is required and must be >= 1."}
		}
		_, seq, err := s.movements.ReleaseBatchTx(ctx, tx, principal, workspaceID, p.BatchID, invapp.ReleaseBatchInput{
			ExpectedVersion: *p.ExpectedVersion,
		})
		return seq, nil, err

	default:
		return 0, nil, fmt.Errorf("%w: unsupported sync action %q", domain.ErrValidation, op.Action)
	}
}

func classifySyncError(opID uuid.UUID, err error) (domain.OperationReceipt, bool) {
	var stockErr *invdomain.InsufficientStockError
	if errors.As(err, &stockErr) {
		code := "INSUFFICIENT_STOCK"
		details := map[string]any{
			"availableQty":   stockErr.AvailableQty,
			"requestedDelta": stockErr.RequestedDelta,
		}
		if stockErr.ItemID != nil {
			details["itemId"] = stockErr.ItemID.String()
		}
		if stockErr.LocationID != nil {
			details["locationId"] = stockErr.LocationID.String()
		}
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptConflict,
			ErrorCode:   &code,
			Message:     "Insufficient stock available.",
			Details:     details,
		}, true
	}

	if errors.Is(err, invdomain.ErrVersionConflict) || errors.Is(err, wsdomain.ErrVersionConflict) {
		code := "VERSION_CONFLICT"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptConflict,
			ErrorCode:   &code,
			Message:     "Resource version conflict.",
		}, true
	}
	if errors.Is(err, invdomain.ErrExpiredBatchBlocked) {
		code := "EXPIRED_BATCH_BLOCKED"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptConflict,
			ErrorCode:   &code,
			Message:     "Expired batch cannot be used for this operation.",
		}, true
	}
	if errors.Is(err, invdomain.ErrQuarantinedBatchBlocked) {
		code := "QUARANTINED_BATCH_BLOCKED"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptConflict,
			ErrorCode:   &code,
			Message:     "Quarantined batch cannot be moved or consumed.",
		}, true
	}

	if errors.Is(err, wsdomain.ErrForbidden) || errors.Is(err, domain.ErrForbidden) {
		code := "FORBIDDEN_PERMISSION"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     "Insufficient permissions for workspace.",
		}, true
	}
	if errors.Is(err, invdomain.ErrNotFound) || errors.Is(err, wsdomain.ErrNotFound) {
		code := "NOT_FOUND"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     "Resource not found.",
		}, true
	}
	if errors.Is(err, invdomain.ErrBatchRequiredPositiveAdjustment) {
		code := "BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     "Batch and expiration date are required for positive adjustment on expirable items.",
		}, true
	}
	if errors.Is(err, invdomain.ErrDuplicateEPC) {
		code := "DUPLICATE_EPC"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     "RFID EPC is already assigned in workspace.",
		}, true
	}
	if errors.Is(err, invdomain.ErrMediaNotConfirmed) {
		code := "MEDIA_NOT_CONFIRMED"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     "Referenced media asset is not confirmed as ready.",
		}, true
	}

	var ruleErr *invdomain.RuleError
	if errors.As(err, &ruleErr) {
		code := "VALIDATION_ERROR"
		var details map[string]any
		if ruleErr.Field != "" {
			details = map[string]any{"field": ruleErr.Field}
		}
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     ruleErr.Message,
			Details:     details,
		}, true
	}

	switch {
	case errors.Is(err, domain.ErrValidation):
		code := "VALIDATION_ERROR"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     strings.TrimPrefix(err.Error(), domain.ErrValidation.Error()+": "),
		}, true
	case errors.Is(err, invdomain.ErrValidation):
		code := "VALIDATION_ERROR"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     strings.TrimPrefix(err.Error(), invdomain.ErrValidation.Error()+": "),
		}, true
	case errors.Is(err, wsdomain.ErrValidation):
		code := "VALIDATION_ERROR"
		return domain.OperationReceipt{
			OperationID: opID,
			Status:      domain.ReceiptRejected,
			ErrorCode:   &code,
			Message:     strings.TrimPrefix(err.Error(), wsdomain.ErrValidation.Error()+": "),
		}, true
	}
	return domain.OperationReceipt{}, false
}

func decodeStrictJSONObject(raw []byte, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return &invdomain.RuleError{Message: "Operation payload must be a JSON object."}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return classifySyncJSONDecodeError(err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return &invdomain.RuleError{Message: "Operation payload must contain a single JSON object."}
	}
	return nil
}

func classifySyncJSONDecodeError(err error) error {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return &invdomain.RuleError{Message: "Malformed JSON in operation payload."}
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return &invdomain.RuleError{
			Field:   typeErr.Field,
			Message: "Invalid field type in operation payload.",
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &invdomain.RuleError{Message: "Operation payload must not be empty or truncated."}
	}
	const unknownPrefix = "json: unknown field "
	if msg := err.Error(); strings.HasPrefix(msg, unknownPrefix) {
		fieldName := strings.Trim(strings.TrimPrefix(msg, unknownPrefix), `"`)
		return &invdomain.RuleError{
			Field:   fieldName,
			Message: "Unknown field in operation payload.",
		}
	}
	return &invdomain.RuleError{Message: "Invalid operation payload."}
}

type syncOptional[T any] struct {
	Set   bool
	Value *T
}

func (o *syncOptional[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		o.Value = nil
		return nil
	}
	var v T
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON token")
	}
	o.Value = &v
	return nil
}

func (o syncOptional[T]) toInv() invdomain.Optional[T] {
	return invdomain.Optional[T]{Set: o.Set, Value: o.Value}
}

type syncCreateLocationPayload struct {
	ID           *uuid.UUID              `json:"id"`
	ParentID     *uuid.UUID              `json:"parentId"`
	Name         string                  `json:"name"`
	Code         string                  `json:"code"`
	LocationType invdomain.LocationType  `json:"locationType"`
	LocationRole *invdomain.LocationRole `json:"locationRole"`
	QRToken      *string                 `json:"qrToken"`
	RFIDEPC      *string                 `json:"rfidEpc"`
	MapX         *string                 `json:"mapX"`
	MapY         *string                 `json:"mapY"`
	Status       *invdomain.RecordStatus `json:"status"`
}

type syncUpdateLocationPayload struct {
	LocationID      uuid.UUID                            `json:"locationId"`
	ExpectedVersion *int                                 `json:"expectedVersion"`
	ParentID        syncOptional[uuid.UUID]              `json:"parentId"`
	Name            syncOptional[string]                 `json:"name"`
	Code            syncOptional[string]                 `json:"code"`
	LocationType    syncOptional[invdomain.LocationType] `json:"locationType"`
	LocationRole    syncOptional[invdomain.LocationRole] `json:"locationRole"`
	QRToken         syncOptional[string]                 `json:"qrToken"`
	RFIDEPC         syncOptional[string]                 `json:"rfidEpc"`
	MapX            syncOptional[string]                 `json:"mapX"`
	MapY            syncOptional[string]                 `json:"mapY"`
	Status          syncOptional[invdomain.RecordStatus] `json:"status"`
}

type syncCreateSupplierPayload struct {
	ID              *uuid.UUID              `json:"id"`
	Name            string                  `json:"name"`
	PhoneCode       *string                 `json:"phoneCode"`
	Phone           *string                 `json:"phone"`
	Email           *string                 `json:"email"`
	AvgLeadTimeDays *int                    `json:"avgLeadTimeDays"`
	Notes           *string                 `json:"notes"`
	Status          *invdomain.RecordStatus `json:"status"`
}

type syncUpdateSupplierPayload struct {
	SupplierID      uuid.UUID                            `json:"supplierId"`
	ExpectedVersion *int                                 `json:"expectedVersion"`
	Name            syncOptional[string]                 `json:"name"`
	PhoneCode       syncOptional[string]                 `json:"phoneCode"`
	Phone           syncOptional[string]                 `json:"phone"`
	Email           syncOptional[string]                 `json:"email"`
	AvgLeadTimeDays syncOptional[int]                    `json:"avgLeadTimeDays"`
	Notes           syncOptional[string]                 `json:"notes"`
	Status          syncOptional[invdomain.RecordStatus] `json:"status"`
}

type syncUOMItemPayload struct {
	ID           *uuid.UUID             `json:"id"`
	UOMCode      string                 `json:"uomCode"`
	UOMLabel     string                 `json:"uomLabel"`
	FactorToBase int                    `json:"factorToBase"`
	Barcode      *string                `json:"barcode"`
	UsageRole    invdomain.UOMUsageRole `json:"usageRole"`
}

func toSyncUOMInputs(in []syncUOMItemPayload) []invapp.ItemUOMWriteInput {
	if in == nil {
		return nil
	}
	out := make([]invapp.ItemUOMWriteInput, 0, len(in))
	for _, u := range in {
		out = append(out, invapp.ItemUOMWriteInput{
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

type syncCreateItemPayload struct {
	ID                  *uuid.UUID              `json:"id"`
	SKU                 *string                 `json:"sku"`
	Barcode             *string                 `json:"barcode"`
	QRToken             *string                 `json:"qrToken"`
	Name                string                  `json:"name"`
	PhotoMediaID        *uuid.UUID              `json:"photoMediaId"`
	TemplateItemCode    *string                 `json:"templateItemCode"`
	ItemKind            invdomain.ItemKind      `json:"itemKind"`
	Category            string                  `json:"category"`
	CustomAttributes    map[string]any          `json:"customAttributes"`
	BaseUnit            invdomain.BaseUnit      `json:"baseUnit"`
	PackSizeNote        *string                 `json:"packSizeNote"`
	MinStock            int                     `json:"minStock"`
	ParLevel            int                     `json:"parLevel"`
	SafetyStockDays     int                     `json:"safetyStockDays"`
	OrderingCost        *string                 `json:"orderingCost"`
	HoldingCostAnnual   *string                 `json:"holdingCostAnnual"`
	PreferredSupplierID *uuid.UUID              `json:"preferredSupplierId"`
	DefaultLocationID   *uuid.UUID              `json:"defaultLocationId"`
	AssetStatus         *invdomain.AssetStatus  `json:"assetStatus"`
	MaintenanceNotes    *string                 `json:"maintenanceNotes"`
	NextMaintenanceDate *string                 `json:"nextMaintenanceDate"`
	LastUnitCost        *string                 `json:"lastUnitCost"`
	LastSalePrice       *string                 `json:"lastSalePrice"`
	Currency            *string                 `json:"currency"`
	Notes               *string                 `json:"notes"`
	Status              *invdomain.RecordStatus `json:"status"`
	UOMs                []syncUOMItemPayload    `json:"uoms"`
}

type syncUpdateItemPayload struct {
	ItemID              uuid.UUID                            `json:"itemId"`
	ExpectedVersion     *int                                 `json:"expectedVersion"`
	SKU                 syncOptional[string]                 `json:"sku"`
	Barcode             syncOptional[string]                 `json:"barcode"`
	QRToken             syncOptional[string]                 `json:"qrToken"`
	Name                syncOptional[string]                 `json:"name"`
	PhotoMediaID        syncOptional[uuid.UUID]              `json:"photoMediaId"`
	TemplateItemCode    syncOptional[string]                 `json:"templateItemCode"`
	ItemKind            syncOptional[invdomain.ItemKind]     `json:"itemKind"`
	Category            syncOptional[string]                 `json:"category"`
	CustomAttributes    syncOptional[map[string]any]         `json:"customAttributes"`
	BaseUnit            syncOptional[invdomain.BaseUnit]     `json:"baseUnit"`
	PackSizeNote        syncOptional[string]                 `json:"packSizeNote"`
	MinStock            syncOptional[int]                    `json:"minStock"`
	ParLevel            syncOptional[int]                    `json:"parLevel"`
	SafetyStockDays     syncOptional[int]                    `json:"safetyStockDays"`
	OrderingCost        syncOptional[string]                 `json:"orderingCost"`
	HoldingCostAnnual   syncOptional[string]                 `json:"holdingCostAnnual"`
	PreferredSupplierID syncOptional[uuid.UUID]              `json:"preferredSupplierId"`
	DefaultLocationID   syncOptional[uuid.UUID]              `json:"defaultLocationId"`
	AssetStatus         syncOptional[invdomain.AssetStatus]  `json:"assetStatus"`
	MaintenanceNotes    syncOptional[string]                 `json:"maintenanceNotes"`
	NextMaintenanceDate syncOptional[string]                 `json:"nextMaintenanceDate"`
	LastUnitCost        syncOptional[string]                 `json:"lastUnitCost"`
	LastSalePrice       syncOptional[string]                 `json:"lastSalePrice"`
	Currency            syncOptional[string]                 `json:"currency"`
	Notes               syncOptional[string]                 `json:"notes"`
	Status              syncOptional[invdomain.RecordStatus] `json:"status"`
	UOMs                syncOptional[[]syncUOMItemPayload]   `json:"uoms"`
}

type syncUpsertItemUOMPayload struct {
	ItemID          uuid.UUID              `json:"itemId"`
	ID              *uuid.UUID             `json:"id"`
	ExpectedVersion *int                   `json:"expectedVersion"`
	UOMCode         string                 `json:"uomCode"`
	UOMLabel        string                 `json:"uomLabel"`
	FactorToBase    int                    `json:"factorToBase"`
	Barcode         *string                `json:"barcode"`
	UsageRole       invdomain.UOMUsageRole `json:"usageRole"`
}

type syncRecordMovementPayload struct {
	ItemID           uuid.UUID               `json:"itemId"`
	LocationID       uuid.UUID               `json:"locationId"`
	TargetLocationID *uuid.UUID              `json:"targetLocationId"`
	MovementKind     invdomain.MovementKind  `json:"movementKind"`
	CaptureMethod    invdomain.CaptureMethod `json:"captureMethod"`
	QtyDelta         int                     `json:"qtyDelta"`
	BatchID          *uuid.UUID              `json:"batchId"`
	BatchCode        *string                 `json:"batchCode"`
	ExpiresAt        *string                 `json:"expiresAt"`
	NewAssetStatus   *invdomain.AssetStatus  `json:"newAssetStatus"`
	UnitCost         *string                 `json:"unitCost"`
	UnitSalePrice    *string                 `json:"unitSalePrice"`
	Currency         *string                 `json:"currency"`
	Reason           *string                 `json:"reason"`
	RFIDTagID        *uuid.UUID              `json:"rfidTagId"`
	OperationID      *uuid.UUID              `json:"operationId"`
	OccurredAt       *time.Time              `json:"occurredAt"`
}

type syncQuarantineBatchPayload struct {
	BatchID          uuid.UUID `json:"batchId"`
	ExpectedVersion  *int      `json:"expectedVersion"`
	QuarantineReason string    `json:"quarantineReason"`
}

type syncReleaseBatchPayload struct {
	BatchID         uuid.UUID `json:"batchId"`
	ExpectedVersion *int      `json:"expectedVersion"`
}
