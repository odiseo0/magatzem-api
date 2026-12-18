package domain

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// IncidentType enumerates rapid floor/dock incident categories in magatzem.incidents.
type IncidentType string

const (
	IncidentDamaged          IncidentType = "damaged"
	IncidentMissingBarcode   IncidentType = "missing_barcode"
	IncidentUnlistedItem     IncidentType = "unlisted_item"
	IncidentQuantityMismatch IncidentType = "quantity_mismatch"
	IncidentExpired          IncidentType = "expired"
	IncidentUnknownRFIDTag   IncidentType = "unknown_rfid_tag"
)

// Valid reports whether t is a supported incident type.
func (t IncidentType) Valid() bool {
	switch t {
	case IncidentDamaged, IncidentMissingBarcode, IncidentUnlistedItem,
		IncidentQuantityMismatch, IncidentExpired, IncidentUnknownRFIDTag:
		return true
	default:
		return false
	}
}

// IncidentStatus enumerates lifecycle states of an incident.
type IncidentStatus string

const (
	IncidentStatusOpen      IncidentStatus = "open"
	IncidentStatusResolved  IncidentStatus = "resolved"
	IncidentStatusDismissed IncidentStatus = "dismissed"
)

// Valid reports whether s is a supported incident status.
func (s IncidentStatus) Valid() bool {
	return s == IncidentStatusOpen || s == IncidentStatusResolved || s == IncidentStatusDismissed
}

// Incident represents a floor/dock exception in magatzem.incidents.
type Incident struct {
	ID               uuid.UUID      `json:"id"`
	WorkspaceID      uuid.UUID      `json:"workspaceId"`
	IncidentType     IncidentType   `json:"incidentType"`
	ItemID           *uuid.UUID     `json:"itemId,omitempty"`
	LocationID       *uuid.UUID     `json:"locationId,omitempty"`
	RestockOrderID   *uuid.UUID     `json:"restockOrderId,omitempty"`
	BatchID          *uuid.UUID     `json:"batchId,omitempty"`
	ScanSessionID    *uuid.UUID     `json:"scanSessionId,omitempty"`
	UnknownEPC       *string        `json:"unknownEpc,omitempty"`
	PhotoMediaID     *uuid.UUID     `json:"photoMediaId,omitempty"`
	Notes            *string        `json:"notes,omitempty"`
	Status           IncidentStatus `json:"status"`
	ActorUserID      *uuid.UUID     `json:"actorUserId,omitempty"`
	ResolvedByUserID *uuid.UUID     `json:"resolvedByUserId,omitempty"`
	CreatedAt        time.Time      `json:"createdAt"`
	ResolvedAt       *time.Time     `json:"resolvedAt,omitempty"`
}

// ValidateIncident validates and normalizes an Incident before insert.
func ValidateIncident(inc *Incident) error {
	if inc == nil {
		return fmt.Errorf("%w: incident is required", ErrValidation)
	}
	if !IsValidUUIDv7(inc.ID) {
		return fmt.Errorf("%w: id must be a valid UUIDv7", ErrValidation)
	}
	if !IsValidUUIDv7(inc.WorkspaceID) {
		return fmt.Errorf("%w: workspaceId must be a valid UUIDv7", ErrValidation)
	}
	if !inc.IncidentType.Valid() {
		return fmt.Errorf("%w: unsupported incidentType %q", ErrValidation, inc.IncidentType)
	}
	if !inc.Status.Valid() {
		return fmt.Errorf("%w: unsupported incident status %q", ErrValidation, inc.Status)
	}

	optUUIDs := []struct {
		name string
		val  *uuid.UUID
	}{
		{"itemId", inc.ItemID},
		{"locationId", inc.LocationID},
		{"restockOrderId", inc.RestockOrderID},
		{"batchId", inc.BatchID},
		{"scanSessionId", inc.ScanSessionID},
		{"photoMediaId", inc.PhotoMediaID},
	}
	for _, u := range optUUIDs {
		if u.val != nil && !IsValidUUIDv7(*u.val) {
			return fmt.Errorf("%w: %s must be a valid UUIDv7", ErrValidation, u.name)
		}
	}

	if inc.UnknownEPC != nil {
		epc, err := SanitizeText(*inc.UnknownEPC)
		if err != nil {
			return err
		}
		if epc == "" || len(epc) > MaxRFIDEPCBytes {
			return fmt.Errorf("%w: unknownEpc must be between 1 and %d bytes", ErrValidation, MaxRFIDEPCBytes)
		}
		norm := strings.ToUpper(epc)
		inc.UnknownEPC = &norm
	}
	if inc.IncidentType == IncidentUnknownRFIDTag && inc.UnknownEPC == nil {
		return fmt.Errorf("%w: unknownEpc is required when incidentType is unknown_rfid_tag", ErrValidation)
	}

	if inc.Notes != nil {
		notes, err := SanitizeText(*inc.Notes)
		if err != nil {
			return err
		}
		if notes == "" {
			inc.Notes = nil
		} else {
			if len(notes) > MaxNotesBytes {
				return fmt.Errorf("%w: notes must be <= %d bytes", ErrValidation, MaxNotesBytes)
			}
			inc.Notes = &notes
		}
	}

	return nil
}

// ABCScope enumerates cycle count ABC scopes in magatzem.cycle_counts.
type ABCScope string

const (
	ABCScopeAll ABCScope = "all"
	ABCScopeA   ABCScope = "A"
	ABCScopeB   ABCScope = "B"
	ABCScopeC   ABCScope = "C"
)

// Valid reports whether s is a valid cycle count ABC scope.
func (s ABCScope) Valid() bool {
	return s == ABCScopeAll || s == ABCScopeA || s == ABCScopeB || s == ABCScopeC
}

// CycleCountStatus enumerates lifecycle states in magatzem.cycle_counts.
type CycleCountStatus string

const (
	CycleCountInProgress CycleCountStatus = "in_progress"
	CycleCountCompleted  CycleCountStatus = "completed"
	CycleCountCancelled  CycleCountStatus = "cancelled"
)

// Valid reports whether s is a valid cycle count status.
func (s CycleCountStatus) Valid() bool {
	return s == CycleCountInProgress || s == CycleCountCompleted || s == CycleCountCancelled
}

// CycleCountLineResolution enumerates line resolutions in magatzem.cycle_count_lines.
type CycleCountLineResolution string

const (
	CycleCountLineUnchanged          CycleCountLineResolution = "unchanged"
	CycleCountLineAdjusted           CycleCountLineResolution = "adjusted"
	CycleCountLinePendingBatchIntake CycleCountLineResolution = "pending_batch_intake"
	CycleCountLineIncident           CycleCountLineResolution = "incident"
)

// CycleCount represents a cycle count session in magatzem.cycle_counts.
type CycleCount struct {
	ID              uuid.UUID        `json:"id"`
	WorkspaceID     uuid.UUID        `json:"workspaceId"`
	LocationID      *uuid.UUID       `json:"locationId,omitempty"`
	ABCScope        ABCScope         `json:"abcScope"`
	Status          CycleCountStatus `json:"status"`
	StartedByUserID uuid.UUID        `json:"startedByUserId"`
	CompletedAt     *time.Time       `json:"completedAt,omitempty"`
	CreatedAt       time.Time        `json:"createdAt"`
	UpdatedAt       time.Time        `json:"updatedAt"`
	Version         int              `json:"version"`
}

// CycleCountLine represents a counted SKU/location line in magatzem.cycle_count_lines.
type CycleCountLine struct {
	ID                uuid.UUID                `json:"id"`
	WorkspaceID       uuid.UUID                `json:"workspaceId"`
	CycleCountID      uuid.UUID                `json:"cycleCountId"`
	ItemID            uuid.UUID                `json:"itemId"`
	LocationID        uuid.UUID                `json:"locationId"`
	SystemQtySnapshot int                      `json:"systemQtySnapshot"`
	CountedQty        int                      `json:"countedQty"`
	Delta             int                      `json:"delta"`
	Resolution        CycleCountLineResolution `json:"resolution"`
}

// CycleCountWithLines bundles a cycle count header with its submitted lines and generated movements.
type CycleCountWithLines struct {
	CycleCount
	Lines            []CycleCountLine `json:"lines"`
	Movements        []Movement       `json:"movements"`
	IdempotentReplay bool             `json:"-"`
}

// RestockOrderStatus enumerates lifecycle states in magatzem.restock_orders.
type RestockOrderStatus string

const (
	RestockStatusDraft     RestockOrderStatus = "draft"
	RestockStatusSent      RestockOrderStatus = "sent"
	RestockStatusReceiving RestockOrderStatus = "receiving"
	RestockStatusReceived  RestockOrderStatus = "received"
	RestockStatusCancelled RestockOrderStatus = "cancelled"
)

// Valid reports whether s is a supported restock order status.
func (s RestockOrderStatus) Valid() bool {
	switch s {
	case RestockStatusDraft, RestockStatusSent, RestockStatusReceiving,
		RestockStatusReceived, RestockStatusCancelled:
		return true
	default:
		return false
	}
}

// RestockSuggestionItem describes a low-stock item needing replenishment.
type RestockSuggestionItem struct {
	ItemID            uuid.UUID  `json:"itemId"`
	SKU               *string    `json:"sku,omitempty"`
	Name              string     `json:"name"`
	BaseUnit          BaseUnit   `json:"baseUnit"`
	DefaultLocationID *uuid.UUID `json:"defaultLocationId,omitempty"`
	CurrentQty        int64      `json:"currentQty"`
	MinStock          int        `json:"minStock"`
	ParLevel          int        `json:"parLevel"`
	SuggestedQty      int        `json:"suggestedQty"`
}

// RestockSuggestionGroup groups replenishment suggestions by preferred supplier.
type RestockSuggestionGroup struct {
	SupplierID      *uuid.UUID              `json:"supplierId,omitempty"`
	SupplierName    *string                 `json:"supplierName,omitempty"`
	PhoneCode       *string                 `json:"phoneCode,omitempty"`
	Phone           *string                 `json:"phone,omitempty"`
	AvgLeadTimeDays *int                    `json:"avgLeadTimeDays,omitempty"`
	Items           []RestockSuggestionItem `json:"items"`
}

// RestockOrder represents a replenishment order header in magatzem.restock_orders.
type RestockOrder struct {
	ID              uuid.UUID          `json:"id"`
	WorkspaceID     uuid.UUID          `json:"workspaceId"`
	SupplierID      *uuid.UUID         `json:"supplierId,omitempty"`
	Status          RestockOrderStatus `json:"status"`
	BlindReceiving  bool               `json:"blindReceiving"`
	Notes           *string            `json:"notes,omitempty"`
	OrderedAt       *time.Time         `json:"orderedAt,omitempty"`
	ReceivedAt      *time.Time         `json:"receivedAt,omitempty"`
	CreatedByUserID uuid.UUID          `json:"createdByUserId"`
	CreatedAt       time.Time          `json:"createdAt"`
	UpdatedAt       time.Time          `json:"updatedAt"`
	Version         int                `json:"version"`
}

// RestockOrderItem represents a line in magatzem.restock_order_items.
type RestockOrderItem struct {
	ID                    uuid.UUID  `json:"id"`
	WorkspaceID           uuid.UUID  `json:"workspaceId"`
	OrderID               uuid.UUID  `json:"orderId"`
	ItemID                uuid.UUID  `json:"itemId"`
	DestinationLocationID *uuid.UUID `json:"destinationLocationId,omitempty"`
	RequestedQty          int        `json:"requestedQty"`
	CountedQty            *int       `json:"countedQty,omitempty"`
	ReceivedQty           int        `json:"receivedQty"`
	DiscrepancyQty        *int       `json:"discrepancyQty,omitempty"`
	UnitCost              *string    `json:"unitCost,omitempty"`
	Currency              *string    `json:"currency,omitempty"`
	BatchCode             *string    `json:"batchCode,omitempty"`
	ExpiresAt             *string    `json:"expiresAt,omitempty"`
}

// RestockOrderWithItems combines a RestockOrder header with its line items.
type RestockOrderWithItems struct {
	RestockOrder
	Items []RestockOrderItem `json:"items"`
}

// ReceiveRestockOrderResult returns the received order, lines, generated movements, and discrepancy incidents.
type ReceiveRestockOrderResult struct {
	RestockOrderWithItems
	Movements        []Movement `json:"movements"`
	Incidents        []Incident `json:"incidents"`
	IdempotentReplay bool       `json:"-"`
}
