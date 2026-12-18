package domain

import (
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/google/uuid"
)

const (
	// ExportReportRetentionDays is the recommended Garage TTL for generated export_report artifacts.
	ExportReportRetentionDays = 7
	// MaxLabelItems bounds synchronous QR/Code128 label sheet PDF generation.
	MaxLabelItems = 500
	// MaxCatalogVisualImages bounds embedded local product thumbnails in a single catalog PDF.
	MaxCatalogVisualImages = 100
	// MaxPDFTableRows bounds inventory/kardex tabular PDF exports to prevent Chromium OOM/timeout.
	MaxPDFTableRows = 2500
)

var (
	ErrValidation         = errors.New("exports validation error")
	ErrNotFound           = errors.New("export job not found")
	ErrPDFUnavailable     = errors.New("pdf rendering service is unavailable")
	ErrStorageUnavailable = errors.New("media storage is unavailable")
)

// ReportKind enumerates supported tabular, analytical, and visual export reports.
type ReportKind string

const (
	ReportInventoryStock    ReportKind = "inventory_stock"
	ReportKardexMovements   ReportKind = "kardex_movements"
	ReportCatalogVisual     ReportKind = "catalog_visual"
	ReportABCClassification ReportKind = "abc_classification"
	ReportReplenishment     ReportKind = "replenishment"
	ReportWeeklyKPIs        ReportKind = "weekly_kpis"
)

// Valid reports whether k is a supported ReportKind.
func (k ReportKind) Valid() bool {
	switch k {
	case ReportInventoryStock, ReportKardexMovements, ReportCatalogVisual,
		ReportABCClassification, ReportReplenishment, ReportWeeklyKPIs:
		return true
	default:
		return false
	}
}

// RequiresAnalyticsRead reports whether k exposes analytical/valuation metrics requiring analytics_read.
func (k ReportKind) RequiresAnalyticsRead() bool {
	switch k {
	case ReportABCClassification, ReportReplenishment, ReportWeeklyKPIs:
		return true
	default:
		return false
	}
}

// SupportsFormat reports whether k can be exported in format f.
func (k ReportKind) SupportsFormat(f ExportFormat) bool {
	if !k.Valid() || !f.Valid() {
		return false
	}
	if k == ReportCatalogVisual {
		return f == FormatPDF
	}
	return true
}

// ExportFormat enumerates supported output file formats for async exports.
type ExportFormat string

const (
	FormatXLSX ExportFormat = "xlsx"
	FormatCSV  ExportFormat = "csv"
	FormatPDF  ExportFormat = "pdf"
)

// Valid reports whether f is a supported ExportFormat.
func (f ExportFormat) Valid() bool {
	return f == FormatXLSX || f == FormatCSV || f == FormatPDF
}

// MimeType returns the canonical MIME type for f.
func (f ExportFormat) MimeType() string {
	switch f {
	case FormatXLSX:
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case FormatCSV:
		return "text/csv"
	case FormatPDF:
		return "application/pdf"
	default:
		return ""
	}
}

// CSVDelimiter enumerates supported CSV field separators.
type CSVDelimiter string

const (
	DelimiterComma     CSVDelimiter = ","
	DelimiterSemicolon CSVDelimiter = ";"
)

// Valid reports whether d is a supported CSV delimiter.
func (d CSVDelimiter) Valid() bool {
	return d == DelimiterComma || d == DelimiterSemicolon
}

// Rune returns the delimiter rune (defaults to comma).
func (d CSVDelimiter) Rune() rune {
	if d == DelimiterSemicolon {
		return ';'
	}
	return ','
}

// JobStatus enumerates export_jobs lifecycle states.
type JobStatus string

const (
	JobStatusQueued    JobStatus = "queued"
	JobStatusRunning   JobStatus = "running"
	JobStatusCompleted JobStatus = "completed"
	JobStatusFailed    JobStatus = "failed"
)

// Valid reports whether s is a valid export job status.
func (s JobStatus) Valid() bool {
	return s == JobStatusQueued || s == JobStatusRunning || s == JobStatusCompleted || s == JobStatusFailed
}

// TemplateEntity enumerates entities eligible for smart .xlsx import templates.
type TemplateEntity string

const (
	TemplateLocations    TemplateEntity = "locations"
	TemplateSuppliers    TemplateEntity = "suppliers"
	TemplateItems        TemplateEntity = "items"
	TemplateItemUOMs     TemplateEntity = "item_uoms"
	TemplateRFIDTags     TemplateEntity = "rfid_tags"
	TemplateInitialStock TemplateEntity = "initial_stock"
)

// Valid reports whether e is a supported template entity.
func (e TemplateEntity) Valid() bool {
	switch e {
	case TemplateLocations, TemplateSuppliers, TemplateItems, TemplateItemUOMs, TemplateRFIDTags, TemplateInitialStock:
		return true
	default:
		return false
	}
}

// LabelPreset enumerates supported label sheet / thermal roll layouts.
type LabelPreset string

const (
	LabelPresetA4Grid       LabelPreset = "a4_grid"
	LabelPresetLetterGrid   LabelPreset = "letter_grid"
	LabelPresetThermal50x30 LabelPreset = "thermal_50x30"
	LabelPresetThermal100x50 LabelPreset = "thermal_100x50"
)

// Valid reports whether p is a supported label preset.
func (p LabelPreset) Valid() bool {
	switch p {
	case LabelPresetA4Grid, LabelPresetLetterGrid, LabelPresetThermal50x30, LabelPresetThermal100x50:
		return true
	default:
		return false
	}
}

// IsValidUUIDv7 reports whether id is an RFC 9562 UUID version 7.
func IsValidUUIDv7(id uuid.UUID) bool {
	return id != uuid.Nil && id.Version() == 7 && id.Variant() == uuid.RFC4122
}

// SanitizeSpreadsheetCell neutralizes OWASP CSV / Excel Formula Injection payloads.
// Any value starting with '=', '+', '-', '@', '\t', or '\r' — including after leading ASCII whitespace —
// is prefixed with a single quote so spreadsheet engines treat it strictly as text.
// Source: https://owasp.org/www-community/attacks/CSV_Injection
func SanitizeSpreadsheetCell(s string) string {
	if s == "" {
		return ""
	}
	if isFormulaTrigger(s[0]) {
		return "'" + s
	}
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if trimmed != "" && isFormulaTrigger(trimmed[0]) {
		return "'" + s
	}
	return s
}

func isFormulaTrigger(b byte) bool {
	switch b {
	case '=', '+', '-', '@', '\t', '\r':
		return true
	default:
		return false
	}
}

// FormatCents formats integer cents into an exact 2-decimal string without float64 rounding.
func FormatCents(cents int64) string {
	sign := ""
	u := uint64(cents)
	if cents < 0 {
		sign = "-"
		u = uint64(^cents) + 1
	}
	return fmt.Sprintf("%s%d.%02d", sign, u/100, u%100)
}

// ParseDecimalToCents parses a canonical decimal string (e.g. "12.50" or "-0.25") into exact cents
// using integer arithmetic (never float64).
func ParseDecimalToCents(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("%w: decimal string is empty", ErrValidation)
	}
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	} else if s[0] == '+' {
		s = s[1:]
	}
	if s == "" {
		return 0, fmt.Errorf("%w: invalid decimal %q", ErrValidation, raw)
	}

	wholeStr, fracStr, hasDot := strings.Cut(s, ".")
	if wholeStr == "" && fracStr == "" {
		return 0, fmt.Errorf("%w: invalid decimal %q", ErrValidation, raw)
	}
	if wholeStr == "" {
		wholeStr = "0"
	}
	for i := 0; i < len(wholeStr); i++ {
		if wholeStr[i] < '0' || wholeStr[i] > '9' {
			return 0, fmt.Errorf("%w: invalid decimal %q", ErrValidation, raw)
		}
	}
	if hasDot {
		if len(fracStr) == 0 || len(fracStr) > 2 {
			return 0, fmt.Errorf("%w: decimal %q must have 1 or 2 fractional digits", ErrValidation, raw)
		}
		for i := 0; i < len(fracStr); i++ {
			if fracStr[i] < '0' || fracStr[i] > '9' {
				return 0, fmt.Errorf("%w: invalid decimal %q", ErrValidation, raw)
			}
		}
		if len(fracStr) == 1 {
			fracStr += "0"
		}
	} else {
		fracStr = "00"
	}

	whole, ok := new(big.Int).SetString(wholeStr, 10)
	if !ok {
		return 0, fmt.Errorf("%w: invalid integer part in %q", ErrValidation, raw)
	}
	frac, ok := new(big.Int).SetString(fracStr, 10)
	if !ok {
		return 0, fmt.Errorf("%w: invalid fractional part in %q", ErrValidation, raw)
	}

	total := new(big.Int).Mul(whole, big.NewInt(100))
	total.Add(total, frac)
	if neg {
		total.Neg(total)
	}
	if !total.IsInt64() {
		return 0, fmt.Errorf("%w: decimal %q overflows int64 cents", ErrValidation, raw)
	}
	return total.Int64(), nil
}
