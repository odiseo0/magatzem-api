package domain

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

const (
	// MaxFileBytes bounds uploaded import files (25 MiB).
	MaxFileBytes int64 = 25 * 1024 * 1024
	// MaxRowsStrict bounds initial_stock and all_or_nothing imports.
	MaxRowsStrict = 2000
	// MaxRowsValidOnly bounds master entity imports in valid_only mode.
	MaxRowsValidOnly = 25000
	// CommitChunkSize sets the deterministic chunk size per DB transaction in valid_only mode.
	CommitChunkSize = 200
	// MaxLocationDepth matches PostgreSQL location hierarchy depth invariant.
	MaxLocationDepth = 64
	// MaxInt32Qty bounds individual integer stock/factor quantities.
	MaxInt32Qty = 2147483647
	// ImportFileRetentionDays is the recommended Garage TTL for import_file & error_report artifacts.
	ImportFileRetentionDays = 30
)

var (
	ErrValidation         = errors.New("imports validation error")
	ErrNotFound           = errors.New("import resource not found")
	ErrConflict           = errors.New("import state conflict")
	ErrStorageUnavailable = errors.New("media storage is unavailable")
	ErrInvalidFileMagic   = errors.New("file magic bytes do not match declared format")
)

// EntityKind enumerates the 6 canonical importable entities.
type EntityKind string

const (
	EntityLocations    EntityKind = "locations"
	EntitySuppliers    EntityKind = "suppliers"
	EntityItems        EntityKind = "items"
	EntityItemUOMs     EntityKind = "item_uoms"
	EntityRFIDTags     EntityKind = "rfid_tags"
	EntityInitialStock EntityKind = "initial_stock"
)

// Valid reports whether e is a supported import entity.
func (e EntityKind) Valid() bool {
	switch e {
	case EntityLocations, EntitySuppliers, EntityItems, EntityItemUOMs, EntityRFIDTags, EntityInitialStock:
		return true
	default:
		return false
	}
}

// AllowsUpsert reports whether entity e supports upsert mode.
func (e EntityKind) AllowsUpsert() bool {
	return e.Valid() && e != EntityInitialStock
}

// AllowsValidOnly reports whether entity e supports valid_only chunked commit.
func (e EntityKind) AllowsValidOnly() bool {
	return e.Valid() && e != EntityInitialStock
}

// FileFormat enumerates supported import spreadsheet formats.
type FileFormat string

const (
	FormatXLSX FileFormat = "xlsx"
	FormatCSV  FileFormat = "csv"
)

// Valid reports whether f is a supported import file format.
func (f FileFormat) Valid() bool {
	return f == FormatXLSX || f == FormatCSV
}

// ImportMode controls whether existing natural keys are rejected or updated.
type ImportMode string

const (
	ImportModeCreateOnly ImportMode = "create_only"
	ImportModeUpsert     ImportMode = "upsert"
)

// Valid reports whether m is a supported import mode.
func (m ImportMode) Valid() bool {
	return m == ImportModeCreateOnly || m == ImportModeUpsert
}

// CommitPolicy controls transaction atomicity across staged rows.
type CommitPolicy string

const (
	PolicyAllOrNothing CommitPolicy = "all_or_nothing"
	PolicyValidOnly    CommitPolicy = "valid_only"
)

// Valid reports whether p is a supported commit policy.
func (p CommitPolicy) Valid() bool {
	return p == PolicyAllOrNothing || p == PolicyValidOnly
}

// DateFormat declares how ambiguous slash/dash non-ISO dates should be parsed.
type DateFormat string

const (
	DateFormatISO DateFormat = "iso"
	DateFormatDMY DateFormat = "dmy"
	DateFormatMDY DateFormat = "mdy"
)

// Valid reports whether d is a supported date format.
func (d DateFormat) Valid() bool {
	return d == DateFormatISO || d == DateFormatDMY || d == DateFormatMDY
}

// DecimalFormat declares whether numeric/monetary strings use dot or comma decimal separators.
type DecimalFormat string

const (
	DecimalDot   DecimalFormat = "dot_decimal"
	DecimalComma DecimalFormat = "comma_decimal"
)

// Valid reports whether f is a supported decimal format.
func (f DecimalFormat) Valid() bool {
	return f == DecimalDot || f == DecimalComma
}

// JobStatus enumerates import_jobs lifecycle states.
type JobStatus string

const (
	JobStatusUploaded            JobStatus = "uploaded"
	JobStatusPreviewed           JobStatus = "previewed"
	JobStatusValidated           JobStatus = "validated"
	JobStatusCommitting          JobStatus = "committing"
	JobStatusCompleted           JobStatus = "completed"
	JobStatusCompletedWithErrors JobStatus = "completed_with_errors"
	JobStatusFailed              JobStatus = "failed"
)

// Valid reports whether s is a supported import job status.
func (s JobStatus) Valid() bool {
	switch s {
	case JobStatusUploaded, JobStatusPreviewed, JobStatusValidated, JobStatusCommitting,
		JobStatusCompleted, JobStatusCompletedWithErrors, JobStatusFailed:
		return true
	default:
		return false
	}
}

// RowStatus enumerates import_job_rows staging/idempotency states.
type RowStatus string

const (
	RowStatusPending   RowStatus = "pending"
	RowStatusValid     RowStatus = "valid"
	RowStatusError     RowStatus = "error"
	RowStatusCommitted RowStatus = "committed"
	RowStatusSkipped   RowStatus = "skipped"
)

// Valid reports whether s is a valid row status.
func (s RowStatus) Valid() bool {
	switch s {
	case RowStatusPending, RowStatusValid, RowStatusError, RowStatusCommitted, RowStatusSkipped:
		return true
	default:
		return false
	}
}

// IsValidUUIDv7 reports whether id is an RFC 9562 UUID version 7.
func IsValidUUIDv7(id uuid.UUID) bool {
	return id != uuid.Nil && id.Version() == 7 && id.Variant() == uuid.RFC4122
}

// MaxRowsFor returns the strict row ceiling for the given (entity, policy) pair.
func MaxRowsFor(entity EntityKind, policy CommitPolicy) int {
	if entity == EntityInitialStock || policy == PolicyAllOrNothing {
		return MaxRowsStrict
	}
	return MaxRowsValidOnly
}

var xlsxMagic = []byte{0x50, 0x4B, 0x03, 0x04}

// ValidateMagicBytes verifies file content signatures match the declared format,
// rejecting forged MIME extensions (e.g. a CSV renamed to .xlsx or a binary masquerading as .csv).
func ValidateMagicBytes(format FileFormat, data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("%w: file is empty", ErrInvalidFileMagic)
	}
	switch format {
	case FormatXLSX:
		if len(data) < len(xlsxMagic) || !bytes.HasPrefix(data, xlsxMagic) {
			return fmt.Errorf("%w: .xlsx file missing ZIP PK magic header", ErrInvalidFileMagic)
		}
		return nil
	case FormatCSV:
		if len(data) >= len(xlsxMagic) && bytes.HasPrefix(data, xlsxMagic) {
			return fmt.Errorf("%w: .csv file appears to be an .xlsx/ZIP archive", ErrInvalidFileMagic)
		}
		// Allow UTF-16LE/BE BOM (decoded prior to NUL inspection); otherwise reject NUL bytes.
		if len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF)) {
			return nil
		}
		if bytes.IndexByte(data, 0x00) >= 0 {
			return fmt.Errorf("%w: .csv file contains binary NUL bytes", ErrInvalidFileMagic)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported file format %q", ErrValidation, format)
	}
}
