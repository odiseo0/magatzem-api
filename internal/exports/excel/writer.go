package excel

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"regexp"

	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	"github.com/xuri/excelize/v2"
)

var strictNumericCSVRe = regexp.MustCompile(`^-?\d+(?:\.\d+)?$`)

// ColumnSpec describes a worksheet column for streaming .xlsx generation.
type ColumnSpec struct {
	Header     string
	Width      float64
	IsTextCode bool
}

// CellValue represents a typed spreadsheet cell written via StreamWriter.
type CellValue struct {
	raw        any
	isTextCode bool
}

// TextCell constructs a user-text cell protected against OWASP Formula Injection.
func TextCell(s string) CellValue {
	return CellValue{raw: domain.SanitizeSpreadsheetCell(s)}
}

// CodeCell constructs an explicit Text (@) identifier cell (SKU, barcode, EPC, batch_code)
// protected against OWASP Formula Injection and Excel scientific-notation coercion.
func CodeCell(s string) CellValue {
	return CellValue{raw: domain.SanitizeSpreadsheetCell(s), isTextCode: true}
}

// IntCell constructs an exact integer cell.
func IntCell(n int64) CellValue {
	return CellValue{raw: n}
}

// MoneyCell constructs an exact decimal money cell from integer cents (never float64).
func MoneyCell(cents int64) CellValue {
	return CellValue{raw: domain.FormatCents(cents), isTextCode: true}
}

// SheetSpec defines a single worksheet in a streamed .xlsx workbook.
type SheetSpec struct {
	Name    string
	Columns []ColumnSpec
	Rows    [][]CellValue
}

// WriteWorkbookStream generates an .xlsx workbook using excelize.NewStreamWriter.
// Source: https://pkg.go.dev/github.com/xuri/excelize/v2#File.NewStreamWriter
func WriteWorkbookStream(sheets ...SheetSpec) ([]byte, error) {
	if len(sheets) == 0 {
		return nil, fmt.Errorf("%w: at least one sheet is required", domain.ErrValidation)
	}

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	headerStyleID, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "#0F172A"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#E2E8F0"}, Pattern: 1},
		Alignment: &excelize.Alignment{Vertical: "center"},
	})
	if err != nil {
		return nil, fmt.Errorf("create header style: %w", err)
	}
	textStyleID, err := f.NewStyle(&excelize.Style{
		NumFmt: 49, // "@" explicit Text format
	})
	if err != nil {
		return nil, fmt.Errorf("create text style: %w", err)
	}

	for idx, spec := range sheets {
		sheetName := spec.Name
		if sheetName == "" {
			sheetName = fmt.Sprintf("Sheet%d", idx+1)
		}
		if idx == 0 {
			if err := f.SetSheetName("Sheet1", sheetName); err != nil {
				return nil, fmt.Errorf("rename default sheet: %w", err)
			}
		} else {
			if _, err := f.NewSheet(sheetName); err != nil {
				return nil, fmt.Errorf("create sheet %s: %w", sheetName, err)
			}
		}

		sw, err := f.NewStreamWriter(sheetName)
		if err != nil {
			return nil, fmt.Errorf("new stream writer for %s: %w", sheetName, err)
		}

		// Column widths, styles, and panes must be set prior to SetRow calls in StreamWriter.
		for cIdx, col := range spec.Columns {
			colNum := cIdx + 1
			width := col.Width
			if width <= 0 {
				width = 18
			}
			if err := sw.SetColWidth(colNum, colNum, width); err != nil {
				return nil, fmt.Errorf("set col width %d: %w", colNum, err)
			}
			if col.IsTextCode {
				if err := sw.SetColStyle(colNum, colNum, textStyleID); err != nil {
					return nil, fmt.Errorf("set col text style %d: %w", colNum, err)
				}
			}
		}

		if err := sw.SetPanes(&excelize.Panes{
			Freeze:      true,
			YSplit:      1,
			TopLeftCell: "A2",
			ActivePane:  "bottomLeft",
		}); err != nil {
			return nil, fmt.Errorf("freeze panes on %s: %w", sheetName, err)
		}

		headerCells := make([]any, len(spec.Columns))
		for cIdx, col := range spec.Columns {
			headerCells[cIdx] = excelize.Cell{
				StyleID: headerStyleID,
				Value:   domain.SanitizeSpreadsheetCell(col.Header),
			}
		}
		if err := sw.SetRow("A1", headerCells); err != nil {
			return nil, fmt.Errorf("write header row: %w", err)
		}

		for rIdx, row := range spec.Rows {
			vals := make([]any, len(row))
			for cIdx, cell := range row {
				isCode := cell.isTextCode || (cIdx < len(spec.Columns) && spec.Columns[cIdx].IsTextCode)
				val := cell.raw
				if str, ok := val.(string); ok {
					val = domain.SanitizeSpreadsheetCell(str)
				}
				if isCode {
					vals[cIdx] = excelize.Cell{StyleID: textStyleID, Value: val}
				} else {
					vals[cIdx] = val
				}
			}
			axis, err := excelize.CoordinatesToCellName(1, rIdx+2)
			if err != nil {
				return nil, fmt.Errorf("cell coordinates row %d: %w", rIdx+2, err)
			}
			if err := sw.SetRow(axis, vals); err != nil {
				return nil, fmt.Errorf("write stream row %d: %w", rIdx+2, err)
			}
		}

		if err := sw.Flush(); err != nil {
			return nil, fmt.Errorf("flush stream writer for %s: %w", sheetName, err)
		}
	}

	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("serialize workbook: %w", err)
	}
	return buf.Bytes(), nil
}

// CSVCell represents a CSV field that is either user/text (OWASP-sanitized) or validated numeric.
type CSVCell struct {
	Value   string
	Numeric bool
}

// WriteCSV emits a UTF-8 BOM CSV byte slice with configurable ',' or ';' delimiter
// and OWASP Formula Injection sanitization on all non-numeric fields.
func WriteCSV(headers []string, rows [][]CSVCell, delimiter rune) ([]byte, error) {
	if delimiter != ',' && delimiter != ';' {
		return nil, fmt.Errorf("%w: unsupported CSV delimiter %q", domain.ErrValidation, delimiter)
	}

	var buf bytes.Buffer
	// UTF-8 BOM for Excel on Windows / Spanish locales.
	buf.Write([]byte{0xEF, 0xBB, 0xBF})

	w := csv.NewWriter(&buf)
	w.Comma = delimiter

	safeHeaders := make([]string, len(headers))
	for i, h := range headers {
		safeHeaders[i] = domain.SanitizeSpreadsheetCell(h)
	}
	if err := w.Write(safeHeaders); err != nil {
		return nil, fmt.Errorf("write csv headers: %w", err)
	}

	for rIdx, row := range rows {
		record := make([]string, len(row))
		for cIdx, cell := range row {
			if cell.Numeric && strictNumericCSVRe.MatchString(cell.Value) {
				record[cIdx] = cell.Value
			} else {
				record[cIdx] = domain.SanitizeSpreadsheetCell(cell.Value)
			}
		}
		if err := w.Write(record); err != nil {
			return nil, fmt.Errorf("write csv row %d: %w", rIdx+1, err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("flush csv writer: %w", err)
	}
	return buf.Bytes(), nil
}

// WriteCSVStrings is a convenience wrapper sanitizing every cell as text.
func WriteCSVStrings(headers []string, rows [][]string, delimiter rune) ([]byte, error) {
	typed := make([][]CSVCell, len(rows))
	for i, r := range rows {
		typed[i] = make([]CSVCell, len(r))
		for j, v := range r {
			typed[i][j] = CSVCell{Value: v}
		}
	}
	return WriteCSV(headers, typed, delimiter)
}
