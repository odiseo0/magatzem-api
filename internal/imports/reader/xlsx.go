package reader

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/xuri/excelize/v2"
)

const (
	// Hard Zip-Bomb bounds enforced when opening .xlsx packages.
	maxUnzipSizeBytes    int64 = 100 << 20 // 100 MiB
	maxUnzipXMLSizeBytes int64 = 32 << 20  // 32 MiB
)

func parseXLSX(data []byte, opts ParseOptions) (ParsedDataset, error) {
	// Stream-safe excelize configuration against CVE-2026-59161 and Zip Bombs.
	// Source: https://pkg.go.dev/github.com/xuri/excelize/v2#Options
	f, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{
		UnzipSizeLimit:    maxUnzipSizeBytes,
		UnzipXMLSizeLimit: maxUnzipXMLSizeBytes,
		RawCellValue:      true,
	})
	if err != nil {
		return ParsedDataset{}, fmt.Errorf("%w: unable to open xlsx workbook: %v", domain.ErrValidation, err)
	}
	defer func() { _ = f.Close() }()

	props, err := f.GetWorkbookProps()
	if err != nil {
		return ParsedDataset{}, fmt.Errorf("%w: inspect workbook properties: %v", domain.ErrValidation, err)
	}
	use1904 := props.Date1904 != nil && *props.Date1904

	var warnings []string
	if use1904 {
		warnings = append(warnings, "Libro Excel detectado con sistema de fechas 1904 (macOS clásico); las fechas seriales se convertirán con época 1904.")
	}

	allSheets := f.GetSheetList()
	visibleSheets := make([]string, 0, len(allSheets))
	for _, s := range allSheets {
		vis, err := f.GetSheetVisible(s)
		if err != nil {
			continue
		}
		if vis || opts.IncludeHiddenSheets {
			visibleSheets = append(visibleSheets, s)
		}
	}
	if len(visibleSheets) == 0 {
		return ParsedDataset{}, fmt.Errorf("%w: workbook has no visible sheets", domain.ErrValidation)
	}

	selected := opts.SheetName
	if selected == "" {
		selected = visibleSheets[0]
	} else {
		found := false
		for _, s := range visibleSheets {
			if s == selected {
				found = true
				break
			}
		}
		if !found {
			return ParsedDataset{}, fmt.Errorf("%w: sheet %q not found or hidden", domain.ErrValidation, selected)
		}
	}

	merges, err := f.GetMergeCells(selected)
	if err == nil && len(merges) > 0 {
		warnings = append(warnings, fmt.Sprintf("La hoja %q contiene %d celdas combinadas; revise que no afecten columnas mapeadas.", selected, len(merges)))
	}

	// Stream rows via f.Rows(sheet) — never GetRows().
	// Source: https://pkg.go.dev/github.com/xuri/excelize/v2#File.Rows
	rowsIter, err := f.Rows(selected)
	if err != nil {
		return ParsedDataset{}, fmt.Errorf("%w: stream rows from %q: %v", domain.ErrValidation, selected, err)
	}
	defer func() { _ = rowsIter.Close() }()

	var (
		headerRowNum int
		headers      []string
		sampleRows   [][]string
		parsedRows   []ParsedRow
		rowIdx       int
		dataRowsSeen int
	)

	for rowsIter.Next() {
		rowIdx++
		cols, err := rowsIter.Columns(excelize.Options{RawCellValue: true})
		if err != nil {
			return ParsedDataset{}, fmt.Errorf("%w: read xlsx row %d: %v", domain.ErrValidation, rowIdx, err)
		}

		if headers == nil {
			if opts.HeaderRow > 0 {
				if rowIdx < opts.HeaderRow {
					continue
				}
				if rowIdx == opts.HeaderRow {
					if isEmptyRow(cols) {
						return ParsedDataset{}, fmt.Errorf("%w: configured headerRow %d is empty", domain.ErrValidation, opts.HeaderRow)
					}
					headers, err = normalizeHeaders(cols)
					if err != nil {
						return ParsedDataset{}, err
					}
					headerRowNum = rowIdx
					continue
				}
			} else {
				if rowIdx > 20 {
					return ParsedDataset{}, fmt.Errorf("%w: no header row detected in first 20 rows", domain.ErrValidation)
				}
				if isEmptyRow(cols) {
					continue
				}
				// Prefer a row with >= 2 non-empty cells if earlier rows are single-cell titles.
				if nonEmptyCount(cols) == 1 && rowIdx < 5 {
					continue
				}
				headers, err = normalizeHeaders(cols)
				if err != nil {
					return ParsedDataset{}, err
				}
				headerRowNum = rowIdx
				continue
			}
		}

		if isEmptyRow(cols) {
			continue
		}
		if domain.IsHeuristicTotalRow(cols) {
			warnings = append(warnings, fmt.Sprintf("Fila %d omitida por detectarse como fila de totales (%s).", rowIdx, strings.TrimSpace(cols[0])))
			continue
		}

		dataRowsSeen++
		if opts.PreviewSampleLimit > 0 {
			aligned := buildParsedRow(rowIdx, headers, cols)
			sampleRows = append(sampleRows, aligned.RawCells)
			if len(sampleRows) >= opts.PreviewSampleLimit {
				break
			}
			continue
		}

		if dataRowsSeen > opts.MaxRows {
			return ParsedDataset{}, fmt.Errorf("%w: row count exceeds maximum allowed limit of %d rows", domain.ErrValidation, opts.MaxRows)
		}

		pr := buildParsedRow(rowIdx, headers, cols)
		parsedRows = append(parsedRows, pr)
		if len(sampleRows) < 5 {
			sampleRows = append(sampleRows, pr.RawCells)
		}
	}
	if err := rowsIter.Error(); err != nil {
		return ParsedDataset{}, fmt.Errorf("%w: iterate xlsx rows: %v", domain.ErrValidation, err)
	}
	if headers == nil {
		return ParsedDataset{}, fmt.Errorf("%w: workbook sheet %q contains no header row", domain.ErrValidation, selected)
	}

	return ParsedDataset{
		Preview: PreviewResult{
			VisibleSheets: visibleSheets,
			SelectedSheet: selected,
			HeaderRow:     headerRowNum,
			EncodingUsed:  "utf-8",
			Date1904:      use1904,
			Headers:       headers,
			SampleRows:    sampleRows,
			Warnings:      warnings,
		},
		Rows: parsedRows,
	}, nil
}
