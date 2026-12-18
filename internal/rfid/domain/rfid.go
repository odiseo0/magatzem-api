package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MaxRFIDEPCBytes = 128
	MaxRFIDTIDBytes = 128
)

var (
	ErrValidation      = errors.New("rfid validation error")
	ErrNotFound        = errors.New("rfid tag not found")
	ErrVersionConflict = errors.New("rfid tag version conflict")
	ErrDuplicateEPC    = errors.New("duplicate rfid epc or tid")
)

// RuleError represents a domain validation or constraint violation with an optional field name.
type RuleError struct {
	Field         string
	Message       string
	Unprocessable bool
}

func (e *RuleError) Error() string { return e.Message }
func (e *RuleError) Unwrap() error { return ErrValidation }

// TagType enumerates physical RFID technology.
type TagType string

const (
	TagTypeUHF TagType = "uhf"
	TagTypeNFC TagType = "nfc"
)

// Valid reports whether t is a supported RFID tag type.
func (t TagType) Valid() bool {
	return t == TagTypeUHF || t == TagTypeNFC
}

// TargetType enumerates what physical entity an RFID tag is bound to.
type TargetType string

const (
	TargetItemUnit      TargetType = "item_unit"
	TargetItemUOMPack   TargetType = "item_uom_pack"
	TargetBatch         TargetType = "batch"
	TargetReusableAsset TargetType = "reusable_asset"
	TargetLocation      TargetType = "location"
)

// Valid reports whether t is a supported RFID target type.
func (t TargetType) Valid() bool {
	switch t {
	case TargetItemUnit, TargetItemUOMPack, TargetBatch, TargetReusableAsset, TargetLocation:
		return true
	default:
		return false
	}
}

// TagStatus enumerates lifecycle states in magatzem.rfid_tags.
type TagStatus string

const (
	TagStatusActive     TagStatus = "active"
	TagStatusDispatched TagStatus = "dispatched"
	TagStatusDetached   TagStatus = "detached"
	TagStatusDamaged    TagStatus = "damaged"
	TagStatusLost       TagStatus = "lost"
)

// Valid reports whether s is a supported RFID tag status.
func (s TagStatus) Valid() bool {
	switch s {
	case TagStatusActive, TagStatusDispatched, TagStatusDetached, TagStatusDamaged, TagStatusLost:
		return true
	default:
		return false
	}
}

// RFIDTag represents a physical RFID UHF/NFC tag binding in magatzem.rfid_tags.
type RFIDTag struct {
	ID          uuid.UUID  `json:"id"`
	WorkspaceID uuid.UUID  `json:"workspaceId"`
	EPC         string     `json:"epc"`
	TID         *string    `json:"tid,omitempty"`
	TagType     TagType    `json:"tagType"`
	TargetType  TargetType `json:"targetType"`
	ItemID      *uuid.UUID `json:"itemId,omitempty"`
	ItemUOMID   *uuid.UUID `json:"itemUomId,omitempty"`
	BatchID     *uuid.UUID `json:"batchId,omitempty"`
	LocationID  *uuid.UUID `json:"locationId,omitempty"`
	Status      TagStatus  `json:"status"`
	AssignedAt  time.Time  `json:"assignedAt"`
	LastSeenAt  *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	Version     int        `json:"version"`
}

// IsValidUUIDv7 reports whether id is an RFC 9562 UUID version 7.
func IsValidUUIDv7(id uuid.UUID) bool {
	return id != uuid.Nil && id.Version() == 7 && id.Variant() == uuid.RFC4122
}

// NormalizeCode trims whitespace, validates UTF-8/non-NUL, and uppercases EPC/TID strings.
func NormalizeCode(raw, field string, maxBytes int) (string, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: %s contains invalid UTF-8 or NUL byte", ErrValidation, field)
	}
	trimmed := strings.ToUpper(strings.TrimSpace(raw))
	if trimmed == "" || len(trimmed) > maxBytes {
		return "", fmt.Errorf("%w: %s must be between 1 and %d bytes", ErrValidation, field, maxBytes)
	}
	return trimmed, nil
}

// ValidateTag enforces ck_mag_rfid_target and normalizes fields in place.
func ValidateTag(tag *RFIDTag) error {
	if tag == nil {
		return fmt.Errorf("%w: rfid tag is required", ErrValidation)
	}
	if !IsValidUUIDv7(tag.ID) {
		return fmt.Errorf("%w: id must be a valid UUIDv7", ErrValidation)
	}
	if !IsValidUUIDv7(tag.WorkspaceID) {
		return fmt.Errorf("%w: workspaceId must be a valid UUIDv7", ErrValidation)
	}
	epc, err := NormalizeCode(tag.EPC, "epc", MaxRFIDEPCBytes)
	if err != nil {
		return err
	}
	tag.EPC = epc

	if tag.TID != nil {
		tid, err := NormalizeCode(*tag.TID, "tid", MaxRFIDTIDBytes)
		if err != nil {
			return err
		}
		tag.TID = &tid
	}
	if !tag.TagType.Valid() {
		return fmt.Errorf("%w: unsupported tagType %q", ErrValidation, tag.TagType)
	}
	if !tag.TargetType.Valid() {
		return fmt.Errorf("%w: unsupported targetType %q", ErrValidation, tag.TargetType)
	}
	if !tag.Status.Valid() {
		return fmt.Errorf("%w: unsupported status %q", ErrValidation, tag.Status)
	}

	optUUIDs := []struct {
		name string
		val  *uuid.UUID
	}{
		{"itemId", tag.ItemID},
		{"itemUomId", tag.ItemUOMID},
		{"batchId", tag.BatchID},
		{"locationId", tag.LocationID},
	}
	for _, u := range optUUIDs {
		if u.val != nil && !IsValidUUIDv7(*u.val) {
			return fmt.Errorf("%w: %s must be a valid UUIDv7", ErrValidation, u.name)
		}
	}

	// Mirror ck_mag_rfid_target from migrations/0002_catalog_stock_batches_operations.sql.
	switch tag.TargetType {
	case TargetItemUnit, TargetReusableAsset:
		if tag.ItemID == nil || tag.BatchID != nil || tag.ItemUOMID != nil {
			return fmt.Errorf("%w: targetType %s requires itemId and forbids batchId/itemUomId", ErrValidation, tag.TargetType)
		}
	case TargetItemUOMPack:
		if tag.ItemID == nil || tag.ItemUOMID == nil || tag.BatchID != nil {
			return fmt.Errorf("%w: targetType item_uom_pack requires itemId and itemUomId and forbids batchId", ErrValidation)
		}
	case TargetBatch:
		if tag.ItemID == nil || tag.BatchID == nil || tag.ItemUOMID != nil {
			return fmt.Errorf("%w: targetType batch requires itemId and batchId and forbids itemUomId", ErrValidation)
		}
	case TargetLocation:
		if tag.LocationID == nil || tag.ItemID != nil || tag.ItemUOMID != nil || tag.BatchID != nil {
			return fmt.Errorf("%w: targetType location requires locationId and forbids itemId/itemUomId/batchId", ErrValidation)
		}
	}

	return nil
}
