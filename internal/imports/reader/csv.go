package reader

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/odiseo0/magatzem-api/internal/imports/domain"
)

func parseCSV(data []byte, opts ParseOptions) (ParsedDataset, error) {
	utf8Text, encodingUsed, warnings, err := domain.DecodeCSVBytes(data)
	if err != nil {
		return ParsedDataset{}, err
	}

	delim := opts.Delimiter
	if delim == "" {
		delim = domain.DetectCSVDelimiter(utf8Text)
	}
	var comma rune
	switch delim {
	case ",":
		comma = ','
	case ";":
		comma = ';'
	case "\t":
		comma = '\t'
	default:
		return ParsedDataset{}, fmt.Errorf("%w: unsupported CSV delimiter %q", domain.ErrValidation, delim)
	}

	r := csv.NewReader(strings.NewReader(utf8Text))
	r.Comma = comma
	r.FieldsPerRecord = -1
	r.LazyQuotes = false

	var (
		headerRowNum int
		headers      []string
		sampleRows   [][]string
		parsedRows   []ParsedRow
		rowIdx       int
		dataRowsSeen int
	)

	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ParsedDataset{}, fmt.Errorf("%w: malformed CSV near row %d: %v", domain.ErrValidation, rowIdx+1, err)
		}
		rowIdx++

		if headers == nil {
			if opts.HeaderRow > 0 {
				if rowIdx < opts.HeaderRow {
					continue
				}
				if rowIdx == opts.HeaderRow {
					if isEmptyRow(rec) {
						return ParsedDataset{}, fmt.Errorf("%w: configured headerRow %d is empty", domain.ErrValidation, opts.HeaderRow)
					}
					headers, err = normalizeHeaders(rec)
					if err != nil {
						return ParsedDataset{}, err
					}
					headerRowNum = rowIdx
					continue
				}
			} else {
				if rowIdx > 20 {
					return ParsedDataset{}, fmt.Errorf("%w: no header row detected in first 20 CSV lines", domain.ErrValidation)
				}
				if isEmptyRow(rec) {
					continue
				}
				if nonEmptyCount(rec) == 1 && rowIdx < 5 {
					continue
				}
				headers, err = normalizeHeaders(rec)
				if err != nil {
					return ParsedDataset{}, err
				}
				headerRowNum = rowIdx
				continue
			}
		}

		if isEmptyRow(rec) {
			continue
		}
		if domain.IsHeuristicTotalRow(rec) {
			warnings = append(warnings, fmt.Sprintf("Fila %d omitida por detectarse como fila de totales (%s).", rowIdx, strings.TrimSpace(rec[0])))
			continue
		}

		dataRowsSeen++
		if opts.PreviewSampleLimit > 0 {
			aligned := buildParsedRow(rowIdx, headers, rec)
			sampleRows = append(sampleRows, aligned.RawCells)
			if len(sampleRows) >= opts.PreviewSampleLimit {
				break
			}
			continue
		}

		if dataRowsSeen > opts.MaxRows {
			return ParsedDataset{}, fmt.Errorf("%w: row count exceeds maximum allowed limit of %d rows", domain.ErrValidation, opts.MaxRows)
		}

		pr := buildParsedRow(rowIdx, headers, rec)
		parsedRows = append(parsedRows, pr)
		if len(sampleRows) < 5 {
			sampleRows = append(sampleRows, pr.RawCells)
		}
	}

	if headers == nil {
		return ParsedDataset{}, fmt.Errorf("%w: CSV contains no header row", domain.ErrValidation)
	}

	return ParsedDataset{
		Preview: PreviewResult{
			HeaderRow:     headerRowNum,
			EncodingUsed:  encodingUsed,
			DelimiterUsed: delim,
			Headers:       headers,
			SampleRows:    sampleRows,
			Warnings:      warnings,
		},
		Rows: parsedRows,
	}, nil
}
