package reader

import (
	"fmt"
	"strings"

	exportsdomain "github.com/odiseo0/magatzem-api/internal/exports/domain"
	"github.com/xuri/excelize/v2"
)

// FailedRow describes a rejected staging row exported into error_report.xlsx.
type FailedRow struct {
	RowNumber int
	RawCells  []string
	Errors    []string
}

// GenerateErrorReportXLSX creates a downloadable Excel workbook containing only rejected rows,
// original cell values protected as Text (@) + OWASP Formula Injection sanitized, and an error_reason column.
func GenerateErrorReportXLSX(headers []string, failed []FailedRow) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	const sheet = "errors"
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		return nil, fmt.Errorf("rename error report sheet: %w", err)
	}

	headerStyle, err := f.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true, Color: "#0F172A"},
		Fill: excelize.Fill{Type: "pattern", Color: []string{"#E2E8F0"}, Pattern: 1},
	})
	if err != nil {
		return nil, fmt.Errorf("create error header style: %w", err)
	}
	textStyle, err := f.NewStyle(&excelize.Style{
		NumFmt: 49, // "@" Text format
	})
	if err != nil {
		return nil, fmt.Errorf("create error text style: %w", err)
	}
	errCellStyle, err := f.NewStyle(&excelize.Style{
		NumFmt: 49,
		Font:   &excelize.Font{Bold: true, Color: "#991B1B"},
		Fill:   excelize.Fill{Type: "pattern", Color: []string{"#FEE2E2"}, Pattern: 1},
	})
	if err != nil {
		return nil, fmt.Errorf("create error highlight style: %w", err)
	}

	sw, err := f.NewStreamWriter(sheet)
	if err != nil {
		return nil, fmt.Errorf("new stream writer for error report: %w", err)
	}

	totalCols := len(headers) + 2
	_ = sw.SetColWidth(1, 1, 12)
	for i := range headers {
		_ = sw.SetColWidth(i+2, i+2, 20)
		_ = sw.SetColStyle(i+2, i+2, textStyle)
	}
	_ = sw.SetColWidth(totalCols, totalCols, 48)
	_ = sw.SetColStyle(totalCols, totalCols, errCellStyle)

	if err := sw.SetPanes(&excelize.Panes{
		Freeze:      true,
		YSplit:      1,
		TopLeftCell: "A2",
		ActivePane:  "bottomLeft",
	}); err != nil {
		return nil, fmt.Errorf("freeze panes on error report: %w", err)
	}

	hdrRow := make([]any, 0, totalCols)
	hdrRow = append(hdrRow, excelize.Cell{StyleID: headerStyle, Value: "row_number"})
	for _, h := range headers {
		hdrRow = append(hdrRow, excelize.Cell{StyleID: headerStyle, Value: exportsdomain.SanitizeSpreadsheetCell(h)})
	}
	hdrRow = append(hdrRow, excelize.Cell{StyleID: headerStyle, Value: "error_reason"})
	if err := sw.SetRow("A1", hdrRow); err != nil {
		return nil, fmt.Errorf("write error report header: %w", err)
	}

	for idx, fr := range failed {
		vals := make([]any, 0, totalCols)
		vals = append(vals, fr.RowNumber)
		for i := range headers {
			var raw string
			if i < len(fr.RawCells) {
				raw = fr.RawCells[i]
			}
			vals = append(vals, excelize.Cell{
				StyleID: textStyle,
				Value:   exportsdomain.SanitizeSpreadsheetCell(raw),
			})
		}
		vals = append(vals, excelize.Cell{
			StyleID: errCellStyle,
			Value:   exportsdomain.SanitizeSpreadsheetCell(strings.Join(fr.Errors, "; ")),
		})
		axis, err := excelize.CoordinatesToCellName(1, idx+2)
		if err != nil {
			return nil, fmt.Errorf("error report coordinates row %d: %w", idx+2, err)
		}
		if err := sw.SetRow(axis, vals); err != nil {
			return nil, fmt.Errorf("write error report row %d: %w", idx+2, err)
		}
	}

	if err := sw.Flush(); err != nil {
		return nil, fmt.Errorf("flush error report: %w", err)
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("serialize error report: %w", err)
	}
	return buf.Bytes(), nil
}
