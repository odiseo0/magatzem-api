package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// MovementKind enumerates immutable Kardex movement types in magatzem.inventory_movements.
type MovementKind string

const (
	MovementPurchaseIn           MovementKind = "purchase_in"
	MovementUsageOut             MovementKind = "usage_out"
	MovementSaleOut              MovementKind = "sale_out"
	MovementTransferOut          MovementKind = "transfer_out"
	MovementTransferIn           MovementKind = "transfer_in"
	MovementCycleCountAdjustment MovementKind = "cycle_count_adjustment"
	MovementWasteExpired         MovementKind = "waste_expired"
	MovementWasteDamaged         MovementKind = "waste_damaged"
	MovementShrinkage            MovementKind = "shrinkage"
	MovementReturnIn             MovementKind = "return_in"
	MovementAssetStatusChange    MovementKind = "asset_status_change"
)

func (k MovementKind) Valid() bool {
	switch k {
	case MovementPurchaseIn, MovementUsageOut, MovementSaleOut,
		MovementTransferOut, MovementTransferIn, MovementCycleCountAdjustment,
		MovementWasteExpired, MovementWasteDamaged, MovementShrinkage,
		MovementReturnIn, MovementAssetStatusChange:
		return true
	default:
		return false
	}
}

func (k MovementKind) IsInflow() bool {
	return k == MovementPurchaseIn || k == MovementReturnIn || k == MovementTransferIn
}

func (k MovementKind) IsOutflow() bool {
	switch k {
	case MovementUsageOut, MovementSaleOut, MovementTransferOut,
		MovementWasteExpired, MovementWasteDamaged, MovementShrinkage:
		return true
	default:
		return false
	}
}

func (k MovementKind) IsTransfer() bool {
	return k == MovementTransferOut || k == MovementTransferIn
}

// ValidateDelta verifies the signed qty_delta rule enforced by ck_mag_mov_delta and int4 bounds.
func (k MovementKind) ValidateDelta(qtyDelta int) error {
	if qtyDelta < -MaxInt32Qty || qtyDelta > MaxInt32Qty {
		return fmt.Errorf("%w: qtyDelta out of 32-bit integer range", ErrValidation)
	}
	switch {
	case !k.Valid():
		return fmt.Errorf("%w: unsupported movementKind %q", ErrValidation, k)
	case k == MovementAssetStatusChange:
		if qtyDelta != 0 {
			return fmt.Errorf("%w: asset_status_change requires qtyDelta = 0", ErrValidation)
		}
	case k.IsInflow():
		if qtyDelta <= 0 {
			return fmt.Errorf("%w: %s requires qtyDelta > 0", ErrValidation, k)
		}
	case k.IsOutflow():
		if qtyDelta >= 0 {
			return fmt.Errorf("%w: %s requires qtyDelta < 0", ErrValidation, k)
		}
	case k == MovementCycleCountAdjustment:
		if qtyDelta == 0 {
			return fmt.Errorf("%w: cycle_count_adjustment requires qtyDelta != 0", ErrValidation)
		}
	}
	return nil
}

// CaptureMethod identifies how a physical movement was captured.
type CaptureMethod string

const (
	CaptureMethodManual      CaptureMethod = "manual"
	CaptureMethodBarcode     CaptureMethod = "barcode"
	CaptureMethodQR          CaptureMethod = "qr"
	CaptureMethodRFIDUHF     CaptureMethod = "rfid_uhf"
	CaptureMethodRFIDNFC     CaptureMethod = "rfid_nfc"
	CaptureMethodExternalAPI CaptureMethod = "external_api"
)

func (m CaptureMethod) Valid() bool {
	switch m {
	case CaptureMethodManual, CaptureMethodBarcode, CaptureMethodQR,
		CaptureMethodRFIDUHF, CaptureMethodRFIDNFC, CaptureMethodExternalAPI:
		return true
	default:
		return false
	}
}

// BatchStatus enumerates FEFO batch lifecycle states in magatzem.batches.
type BatchStatus string

const (
	BatchStatusActive      BatchStatus = "active"
	BatchStatusQuarantined BatchStatus = "quarantined"
	BatchStatusDepleted    BatchStatus = "depleted"
)

func (s BatchStatus) Valid() bool {
	switch s {
	case BatchStatusActive, BatchStatusQuarantined, BatchStatusDepleted:
		return true
	default:
		return false
	}
}

// MovementRuleInput holds domain invariants evaluated before executing a Kardex movement.
type MovementRuleInput struct {
	ItemKind         ItemKind
	MovementKind     MovementKind
	CaptureMethod    CaptureMethod
	LocationID       uuid.UUID
	TargetLocationID *uuid.UUID
	QtyDelta         int
	BatchID          *uuid.UUID
	BatchCode        *string
	ExpiresAt        *time.Time
	UnitCost         *string
	UnitSalePrice    *string
	Currency         *string
	Reason           *string
}

// ValidateMovementRule enforces Kardex domain invariants across item_kind, sign, transfer target, and batches.
func ValidateMovementRule(in MovementRuleInput) error {
	if !in.ItemKind.Valid() {
		return fmt.Errorf("%w: unsupported itemKind %q", ErrValidation, in.ItemKind)
	}
	if err := in.MovementKind.ValidateDelta(in.QtyDelta); err != nil {
		return err
	}
	if !in.CaptureMethod.Valid() {
		return fmt.Errorf("%w: unsupported captureMethod %q", ErrValidation, in.CaptureMethod)
	}
	if !IsValidUUIDv7(in.LocationID) {
		return fmt.Errorf("%w: locationId must be a valid UUIDv7", ErrValidation)
	}

	if in.MovementKind.IsTransfer() {
		if in.TargetLocationID == nil || !IsValidUUIDv7(*in.TargetLocationID) {
			return fmt.Errorf("%w: targetLocationId must be a valid UUIDv7 for transfers", ErrValidation)
		}
		if *in.TargetLocationID == in.LocationID {
			return fmt.Errorf("%w: targetLocationId must differ from locationId", ErrValidation)
		}
	} else if in.TargetLocationID != nil {
		return fmt.Errorf("%w: targetLocationId is only allowed for transfer movements", ErrValidation)
	}

	if in.MovementKind == MovementAssetStatusChange && in.ItemKind != ItemKindReusableAsset {
		return fmt.Errorf("%w: asset_status_change is only valid for reusable_asset items", ErrValidation)
	}

	hasBatchRef := in.BatchID != nil
	hasNewBatch := in.BatchCode != nil || in.ExpiresAt != nil

	if hasBatchRef && hasNewBatch {
		return fmt.Errorf("%w: batchId cannot be combined with batchCode or expiresAt", ErrValidation)
	}
	if in.BatchID != nil && !IsValidUUIDv7(*in.BatchID) {
		return fmt.Errorf("%w: batchId must be a valid UUIDv7", ErrValidation)
	}
	if in.BatchCode != nil {
		code, err := SanitizeText(*in.BatchCode)
		if err != nil {
			return err
		}
		if code == "" || len(code) > MaxCodeBytes {
			return fmt.Errorf("%w: batchCode must be between 1 and %d bytes", ErrValidation, MaxCodeBytes)
		}
	}
	if in.ExpiresAt != nil && in.ExpiresAt.IsZero() {
		return fmt.Errorf("%w: expiresAt must be a valid non-zero date", ErrValidation)
	}

	if in.ItemKind != ItemKindExpirableConsumable {
		if hasBatchRef || hasNewBatch {
			return fmt.Errorf("%w: batches are only supported for expirable_consumable items", ErrValidation)
		}
	} else {
		if (in.BatchCode == nil) != (in.ExpiresAt == nil) {
			return fmt.Errorf("%w: batchCode and expiresAt must be provided together", ErrValidation)
		}
		if hasNewBatch && (in.MovementKind.IsOutflow() || (in.MovementKind == MovementCycleCountAdjustment && in.QtyDelta < 0)) {
			return fmt.Errorf("%w: batchCode and expiresAt are only allowed on inflows or positive adjustments", ErrValidation)
		}
		if in.MovementKind == MovementCycleCountAdjustment && in.QtyDelta > 0 && !hasBatchRef && !hasNewBatch {
			return ErrBatchRequiredPositiveAdjustment
		}
		if in.MovementKind.IsInflow() && !hasBatchRef && !hasNewBatch {
			return fmt.Errorf("%w: batchCode and expiresAt (or batchId) are required for expirable_consumable inflows", ErrValidation)
		}
	}

	if err := ValidateMoneyCurrencyPair([]*string{in.UnitCost, in.UnitSalePrice}, in.Currency); err != nil {
		return err
	}

	if in.Reason != nil {
		r, err := SanitizeText(*in.Reason)
		if err != nil {
			return err
		}
		if r == "" || len(r) > MaxReasonBytes {
			return fmt.Errorf("%w: reason must be between 1 and %d bytes when provided", ErrValidation, MaxReasonBytes)
		}
	}

	return nil
}

// Movement represents an immutable append-only Kardex entry in magatzem.inventory_movements.
type Movement struct {
	ID                 uuid.UUID     `json:"id"`
	WorkspaceID        uuid.UUID     `json:"workspaceId"`
	ItemID             uuid.UUID     `json:"itemId"`
	LocationID         uuid.UUID     `json:"locationId"`
	TargetLocationID   *uuid.UUID    `json:"targetLocationId,omitempty"`
	BatchID            *uuid.UUID    `json:"batchId,omitempty"`
	RFIDTagID          *uuid.UUID    `json:"rfidTagId,omitempty"`
	RestockOrderID     *uuid.UUID    `json:"restockOrderId,omitempty"`
	CycleCountID       *uuid.UUID    `json:"cycleCountId,omitempty"`
	ScanSessionID      *uuid.UUID    `json:"scanSessionId,omitempty"`
	MovementKind       MovementKind  `json:"movementKind"`
	CaptureMethod      CaptureMethod `json:"captureMethod"`
	QtyDelta           int           `json:"qtyDelta"`
	QtyBefore          int           `json:"qtyBefore"`
	QtyAfter           int           `json:"qtyAfter"`
	UnitCost           *string       `json:"unitCost,omitempty"`
	UnitSalePrice      *string       `json:"unitSalePrice,omitempty"`
	Currency           *string       `json:"currency,omitempty"`
	Reason             *string       `json:"reason,omitempty"`
	ActorUserID        *uuid.UUID    `json:"actorUserId,omitempty"`
	IntegrationTokenID *uuid.UUID    `json:"integrationTokenId,omitempty"`
	OperationID        *uuid.UUID    `json:"operationId,omitempty"`
	OccurredAt         time.Time     `json:"occurredAt"`
	CreatedAt          time.Time     `json:"createdAt"`
}

// RecordMovementResult carries the immutable Kardex rows and resulting balance/batch state.
type RecordMovementResult struct {
	Movements        []Movement     `json:"movements"`
	StockBalances    []StockBalance `json:"stockBalances"`
	Batches          []Batch        `json:"batches,omitempty"`
	Item             *Item          `json:"item,omitempty"`
	IdempotentReplay bool           `json:"-"`
	RequestHash      string         `json:"-"`
}
