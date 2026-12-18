package reader

import (
	"fmt"
	"strings"

	"github.com/odiseo0/magatzem-api/internal/imports/domain"
)

// ParseOptions configures preview and streaming parsing of .xlsx and .csv spreadsheets.
type ParseOptions struct {
	SheetName           string
	IncludeHiddenSheets bool
	HeaderRow           int    // 0 = auto-detect in first 20 rows
	Delimiter           string // optional CSV override: ",", ";", or "\t"
	MaxRows             int    // 0 = domain.MaxRowsValidOnly
	PreviewSampleLimit  int    // > 0 stops early after preview samples (used by Preview)
}

// ParsedRow represents a single data row extracted from a spreadsheet stream.
type ParsedRow struct {
	RowNumber int               // 1-based spreadsheet row index
	RawCells  []string          // Raw cell strings aligned with Headers
	Values    map[string]string // Header -> raw string value
}

// PreviewResult summarizes detected spreadsheet structure for mapping confirmation.
type PreviewResult struct {
	VisibleSheets []string   `json:"visibleSheets"`
	SelectedSheet string     `json:"selectedSheet,omitempty"`
	HeaderRow     int        `json:"headerRow"`
	EncodingUsed  string     `json:"encodingUsed"`
	DelimiterUsed string     `json:"delimiterUsed,omitempty"`
	Date1904      bool       `json:"date1904"`
	Headers       []string   `json:"headers"`
	SampleRows    [][]string `json:"sampleRows"`
	Warnings      []string   `json:"warnings"`
}

// ParsedDataset holds streaming parse results ready for dry-run validation.
type ParsedDataset struct {
	Preview PreviewResult
	Rows    []ParsedRow
}

// Preview inspects magic bytes, sheets/delimiter/encoding, header row, and up to 5 sample rows.
func Preview(format domain.FileFormat, data []byte, opts ParseOptions) (PreviewResult, error) {
	if opts.PreviewSampleLimit <= 0 {
		opts.PreviewSampleLimit = 5
	}
	ds, err := Parse(format, data, opts)
	if err != nil {
		return PreviewResult{}, err
	}
	return ds.Preview, nil
}

// Parse validates magic bytes and streams all non-empty rows from .xlsx or .csv.
func Parse(format domain.FileFormat, data []byte, opts ParseOptions) (ParsedDataset, error) {
	if err := domain.ValidateMagicBytes(format, data); err != nil {
		return ParsedDataset{}, err
	}
	if opts.HeaderRow < 0 || opts.HeaderRow > 20 {
		return ParsedDataset{}, fmt.Errorf("%w: headerRow must be between 1 and 20", domain.ErrValidation)
	}
	if opts.MaxRows <= 0 {
		opts.MaxRows = domain.MaxRowsValidOnly
	}
	switch format {
	case domain.FormatXLSX:
		return parseXLSX(data, opts)
	case domain.FormatCSV:
		return parseCSV(data, opts)
	default:
		return ParsedDataset{}, fmt.Errorf("%w: unsupported file format %q", domain.ErrValidation, format)
	}
}

func isEmptyRow(cells []string) bool {
	for _, c := range cells {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

func nonEmptyCount(cells []string) int {
	n := 0
	for _, c := range cells {
		if strings.TrimSpace(c) != "" {
			n++
		}
	}
	return n
}

func normalizeHeaders(raw []string) ([]string, error) {
	headers := make([]string, len(raw))
	seen := make(map[string]int)
	for i, c := range raw {
		h := strings.TrimSpace(c)
		if h == "" {
			h = fmt.Sprintf("column_%d", i+1)
		}
		if prev, dup := seen[h]; dup {
			return nil, fmt.Errorf("%w: duplicate spreadsheet header %q (columns %d and %d)", domain.ErrValidation, h, prev+1, i+1)
		}
		seen[h] = i
		headers[i] = h
	}
	if len(headers) == 0 {
		return nil, fmt.Errorf("%w: header row contains no columns", domain.ErrValidation)
	}
	return headers, nil
}

func buildParsedRow(rowNum int, headers, raw []string) ParsedRow {
	aligned := make([]string, len(headers))
	vals := make(map[string]string, len(headers))
	for i, h := range headers {
		var v string
		if i < len(raw) {
			v = raw[i]
		}
		aligned[i] = v
		vals[h] = v
	}
	return ParsedRow{
		RowNumber: rowNum,
		RawCells:  aligned,
		Values:    vals,
	}
}
