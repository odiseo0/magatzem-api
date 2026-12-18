package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const (
	DefaultChangesLimit = 500
	MaxChangesLimit     = 500
	MaxBatchOperations  = 100
	MaxDeviceIDBytes    = 120

	AudienceInventory = "inventory"
	AudienceMembers   = "members"
)

var (
	ErrValidation    = errors.New("sync validation error")
	ErrForbidden     = errors.New("sync permission forbidden")
	ErrNotFound      = errors.New("sync resource not found")
	ErrConflict      = errors.New("sync conflict error")
	ErrUnprocessable = errors.New("sync unprocessable error")
)

// ReceiptStatus identifies the outcome persisted for an idempotent sync operation.
type ReceiptStatus string

const (
	ReceiptApplied  ReceiptStatus = "applied"
	ReceiptConflict ReceiptStatus = "conflict"
	ReceiptRejected ReceiptStatus = "rejected"
)

// Sync action names from docs/api-v1.md §3.
const (
	ActionCreateLocation  = "CreateLocation"
	ActionUpdateLocation  = "UpdateLocation"
	ActionCreateSupplier  = "CreateSupplier"
	ActionUpdateSupplier  = "UpdateSupplier"
	ActionCreateItem      = "CreateItem"
	ActionUpdateItem      = "UpdateItem"
	ActionUpsertItemUom   = "UpsertItemUom"
	ActionRecordMovement  = "RecordMovement"
	ActionQuarantineBatch = "QuarantineBatch"
	ActionReleaseBatch    = "ReleaseBatch"

	ActionApplyStarterTemplate = "ApplyStarterTemplate"
	ActionSubmitCycleCount     = "SubmitCycleCount"
	ActionCreateIncident       = "CreateIncident"
	ActionResolveIncident      = "ResolveIncident"
	ActionUpsertRestockOrder   = "UpsertRestockOrder"
	ActionSendRestockOrder     = "SendRestockOrder"
	ActionReceiveRestockOrder  = "ReceiveRestockOrder"
	ActionRegisterRfidTag      = "RegisterRfidTag"
	ActionUpdateRfidTag        = "UpdateRfidTag"

	ActionSetMemberPermissions         = "SetMemberPermissions"
	ActionCreateIntegrationToken       = "CreateIntegrationToken"
	ActionRevokeIntegrationToken       = "RevokeIntegrationToken"
	ActionResolveEscalatedSyncConflict = "ResolveEscalatedSyncConflict"
	ActionIngestRfidScanSession        = "IngestRfidScanSession"
)

// IsSupportedPhase1Action reports whether action is implemented for Phase 1 /v1/sync/operations dispatch.
func IsSupportedPhase1Action(action string) bool {
	switch strings.TrimSpace(action) {
	case ActionCreateLocation, ActionUpdateLocation,
		ActionCreateSupplier, ActionUpdateSupplier,
		ActionCreateItem, ActionUpdateItem, ActionUpsertItemUom,
		ActionRecordMovement, ActionQuarantineBatch, ActionReleaseBatch:
		return true
	default:
		return false
	}
}

// IsSupportedSyncAction reports whether action is supported via POST /v1/sync/operations (Phase 1 + Phase 2).
func IsSupportedSyncAction(action string) bool {
	if IsSupportedPhase1Action(action) {
		return true
	}
	switch strings.TrimSpace(action) {
	case ActionApplyStarterTemplate,
		ActionSubmitCycleCount,
		ActionCreateIncident,
		ActionResolveIncident,
		ActionUpsertRestockOrder,
		ActionSendRestockOrder,
		ActionReceiveRestockOrder,
		ActionRegisterRfidTag,
		ActionUpdateRfidTag:
		return true
	default:
		return false
	}
}

// IsOnlineOnlyAction reports whether action must never execute through /v1/sync/operations.
func IsOnlineOnlyAction(action string) bool {
	switch strings.TrimSpace(action) {
	case ActionSetMemberPermissions,
		ActionCreateIntegrationToken,
		ActionRevokeIntegrationToken,
		ActionResolveEscalatedSyncConflict,
		ActionIngestRfidScanSession:
		return true
	default:
		return false
	}
}

// SyncSnapshot is the consistent REPEATABLE READ state downloaded by offline-first clients.
type SyncSnapshot struct {
	Cursor            int64                        `json:"cursor"`
	GeneratedAt       time.Time                    `json:"generatedAt"`
	Workspace         wsdomain.WorkspaceContext    `json:"workspace"`
	Locations         []invdomain.Location         `json:"locations"`
	Suppliers         []invdomain.Supplier         `json:"suppliers"`
	Items             []invdomain.Item             `json:"items"`
	ItemUOMs          []invdomain.ItemUOM          `json:"itemUoms"`
	StockBalances     []invdomain.StockBalance     `json:"stockBalances"`
	Batches           []invdomain.Batch            `json:"batches"`
	RFIDTags          []rfiddomain.RFIDTag         `json:"rfidTags"`
	Movements         []invdomain.Movement         `json:"movements"`
	RestockOrders     []invdomain.RestockOrder     `json:"restockOrders"`
	RestockOrderItems []invdomain.RestockOrderItem `json:"restockOrderItems"`
	CycleCounts       []invdomain.CycleCount       `json:"cycleCounts"`
	Incidents         []invdomain.Incident         `json:"incidents"`
}

// SyncChange represents a single ordered delta entry from magatzem.sync_change_log.
type SyncChange struct {
	Seq        int64           `json:"seq"`
	Audience   string          `json:"audience"`
	EntityType string          `json:"entityType"`
	EntityID   uuid.UUID       `json:"entityId"`
	ChangeKind string          `json:"changeKind"`
	Payload    json.RawMessage `json:"payload"`
	OccurredAt time.Time       `json:"occurredAt"`
}

// SyncChangesResult carries paginated incremental deltas from GET /v1/sync/changes.
type SyncChangesResult struct {
	Cursor           int64        `json:"cursor"`
	NextCursor       int64        `json:"nextCursor"`
	HasMore          bool         `json:"hasMore"`
	RequiresSnapshot bool         `json:"requiresSnapshot"`
	Changes          []SyncChange `json:"changes"`
}

// ResolutionKind identifies how an escalated sync conflict receipt was resolved.
type ResolutionKind string

const (
	ResolutionRetry   ResolutionKind = "retry"
	ResolutionDiscard ResolutionKind = "discard"
)

// Valid reports whether k is a supported sync conflict resolution kind.
func (k ResolutionKind) Valid() bool {
	return k == ResolutionRetry || k == ResolutionDiscard
}

// ResolveConflictResult is returned by POST /v1/sync/conflicts/{operationId}/resolve.
type ResolveConflictResult struct {
	OperationID            uuid.UUID      `json:"operationId"`
	Action                 string         `json:"action"`
	Status                 ReceiptStatus  `json:"status"`
	ResolutionKind         ResolutionKind `json:"resolution"`
	ResolutionNote         *string        `json:"note,omitempty"`
	ResolvedByUserID       uuid.UUID      `json:"resolvedByUserId"`
	ResolvedAt             time.Time      `json:"resolvedAt"`
	ReplacementOperationID *uuid.UUID     `json:"replacementOperationId,omitempty"`
	PendingReviewCount     int            `json:"pendingReviewCount"`
	IdempotentReplay       bool           `json:"-"`
}

// OperationEnvelope represents one client-submitted offline operation in POST /v1/sync/operations.
type OperationEnvelope struct {
	OperationID uuid.UUID       `json:"operationId"`
	Action      string          `json:"action"`
	OccurredAt  *time.Time      `json:"occurredAt,omitempty"`
	Payload     json.RawMessage `json:"payload"`
}

// OperationReceipt is the per-operation idempotent receipt returned by POST /v1/sync/operations.
type OperationReceipt struct {
	OperationID uuid.UUID      `json:"operationId"`
	Status      ReceiptStatus  `json:"status"`
	Cursor      *int64         `json:"cursor,omitempty"`
	ErrorCode   *string        `json:"errorCode,omitempty"`
	Message     string         `json:"message,omitempty"`
	Details     map[string]any `json:"details,omitempty"`
}

// SyncOperationsResult wraps ordered receipts for a batch sync request.
type SyncOperationsResult struct {
	Results []OperationReceipt `json:"results"`
}

func trimInvValidation(err error) string {
	return strings.TrimPrefix(err.Error(), invdomain.ErrValidation.Error()+": ")
}

// ValidateChangesQuery validates cursor, limit, and optional audience parameters for GET /v1/sync/changes.
func ValidateChangesQuery(cursor int64, limit int, audience string) (int, string, error) {
	if cursor < 0 {
		return 0, "", fmt.Errorf("%w: cursor must be >= 0", ErrValidation)
	}
	if limit == 0 {
		limit = DefaultChangesLimit
	}
	if limit < 1 || limit > MaxChangesLimit {
		return 0, "", fmt.Errorf("%w: limit must be between 1 and %d", ErrValidation, MaxChangesLimit)
	}
	cleanAud, err := invdomain.SanitizeText(audience)
	if err != nil {
		return 0, "", fmt.Errorf("%w: invalid audience: %s", ErrValidation, trimInvValidation(err))
	}
	if cleanAud != "" && cleanAud != AudienceInventory && cleanAud != AudienceMembers {
		return 0, "", fmt.Errorf("%w: audience must be 'inventory' or 'members'", ErrValidation)
	}
	return limit, cleanAud, nil
}

// ValidateOperationsBatch validates batch-level framing fields before per-operation dispatch.
func ValidateOperationsBatch(deviceID string, ops []OperationEnvelope) (string, error) {
	cleanDevice, err := invdomain.SanitizeText(deviceID)
	if err != nil {
		return "", fmt.Errorf("%w: invalid deviceId: %s", ErrValidation, trimInvValidation(err))
	}
	if cleanDevice == "" || len(cleanDevice) > MaxDeviceIDBytes {
		return "", fmt.Errorf("%w: deviceId must be between 1 and %d bytes", ErrValidation, MaxDeviceIDBytes)
	}
	for _, r := range cleanDevice {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: deviceId must not contain control characters", ErrValidation)
		}
	}
	if len(ops) == 0 || len(ops) > MaxBatchOperations {
		return "", fmt.Errorf("%w: operations must contain between 1 and %d entries", ErrValidation, MaxBatchOperations)
	}
	for i := range ops {
		if !invdomain.IsValidUUIDv7(ops[i].OperationID) {
			return "", fmt.Errorf("%w: operations[%d].operationId must be a valid UUIDv7", ErrValidation, i)
		}
		cleanAction, err := invdomain.SanitizeText(ops[i].Action)
		if err != nil {
			return "", fmt.Errorf("%w: operations[%d].action is invalid", ErrValidation, i)
		}
		if cleanAction == "" || len(cleanAction) > 80 {
			return "", fmt.Errorf("%w: operations[%d].action must be between 1 and 80 bytes", ErrValidation, i)
		}
		ops[i].Action = cleanAction
		if ops[i].OccurredAt != nil && ops[i].OccurredAt.IsZero() {
			return "", fmt.Errorf("%w: operations[%d].occurredAt must be non-zero when provided", ErrValidation, i)
		}
		trimmedPayload := bytes.TrimSpace(ops[i].Payload)
		if len(trimmedPayload) == 0 || trimmedPayload[0] != '{' || !json.Valid(trimmedPayload) {
			return "", fmt.Errorf("%w: operations[%d].payload must be a valid JSON object", ErrValidation, i)
		}
	}
	return cleanDevice, nil
}
