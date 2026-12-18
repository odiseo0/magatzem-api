package domain

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

var (
	scientificNotationRe = regexp.MustCompile(`^[+-]?\d+(?:[.,]\d+)?[eE][+-]?\d+$`)
	isoDateRe            = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	slashOrDashDateRe    = regexp.MustCompile(`^(\d{1,2})[/-](\d{1,2})[/-](\d{4})$`)
	groupedThousandsRe   = regexp.MustCompile(`^\d{1,3}(?:[.,]\d{3})*$`)

	formulaErrorTokens = map[string]bool{
		"#REF!":   true,
		"#N/A":    true,
		"#VALUE!": true,
		"#DIV/0!": true,
		"#NAME?":  true,
		"#NUM!":   true,
		"#NULL!":  true,
		"#SPILL!": true,
		"#CALC!":  true,
	}
)

// DecodeCSVBytes strips BOMs and normalizes UTF-8, UTF-16LE/BE, or Windows-1252 (CP-1252) CSV bytes into UTF-8.
func DecodeCSVBytes(raw []byte) (utf8Text string, encodingUsed string, warnings []string, err error) {
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		dec := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder()
		out, err := dec.Bytes(raw)
		if err != nil {
			return "", "", nil, fmt.Errorf("%w: invalid UTF-16LE CSV encoding", ErrValidation)
		}
		return strings.TrimPrefix(string(out), "\uFEFF"), "utf-16le", []string{"Archivo convertido desde UTF-16LE hacia UTF-8."}, nil
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		dec := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder()
		out, err := dec.Bytes(raw)
		if err != nil {
			return "", "", nil, fmt.Errorf("%w: invalid UTF-16BE CSV encoding", ErrValidation)
		}
		return strings.TrimPrefix(string(out), "\uFEFF"), "utf-16be", []string{"Archivo convertido desde UTF-16BE hacia UTF-8."}, nil
	}

	// Strip UTF-8 BOM if present.
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(cleaned) {
		return string(cleaned), "utf-8", nil, nil
	}

	// Fallback cleanly to Windows-1252 (common in legacy Spanish/LatAm Excel CSV exports).
	out, err := charmap.Windows1252.NewDecoder().Bytes(cleaned)
	if err != nil {
		return "", "", nil, fmt.Errorf("%w: file is neither valid UTF-8 nor Windows-1252", ErrValidation)
	}
	return string(out), "windows-1252", []string{"Archivo legacy decodificado desde Windows-1252 (CP-1252) hacia UTF-8."}, nil
}

// DetectCSVDelimiter scores ',', ';', and '\t' across up to the first 10 non-empty lines
// and returns the delimiter with highest consistent multi-column structure.
func DetectCSVDelimiter(utf8Text string) string {
	lines := make([]string, 0, 10)
	for _, ln := range strings.Split(strings.ReplaceAll(utf8Text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		lines = append(lines, ln)
		if len(lines) == 10 {
			break
		}
	}
	if len(lines) == 0 {
		return ","
	}
	sample := strings.Join(lines, "\n")

	candidates := []rune{',', ';', '\t'}
	bestDelim := ","
	bestScore := -1
	for _, cand := range candidates {
		r := csv.NewReader(strings.NewReader(sample))
		r.Comma = cand
		r.FieldsPerRecord = -1
		recs, err := r.ReadAll()
		if err != nil || len(recs) == 0 {
			continue
		}
		colCount := len(recs[0])
		if colCount <= 1 {
			continue
		}
		consistent := 0
		for _, rec := range recs {
			if len(rec) == colCount {
				consistent++
			}
		}
		score := consistent*1000 + colCount
		if score > bestScore {
			bestScore = score
			bestDelim = string(cand)
		}
	}
	return bestDelim
}

// IsFormulaError reports whether raw contains an Excel formula error token (#REF!, #N/A, #DIV/0!, etc.).
func IsFormulaError(raw string) bool {
	return formulaErrorTokens[strings.ToUpper(strings.TrimSpace(raw))]
}

// ValidateIdentifierCode checks SKU, barcode, QR token, EPC, TID, location code, UOM code, and batch code
// against broken Excel formulas, scientific notation corruption (7.59123E+12), and control characters.
func ValidateIdentifierCode(field, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if IsFormulaError(trimmed) {
		return "", fmt.Errorf("%w: %s contains broken Excel formula %q", ErrValidation, field, trimmed)
	}
	if scientificNotationRe.MatchString(trimmed) {
		return "", fmt.Errorf("%w: %s %q is corrupted by Excel scientific notation; format column as Text (@)", ErrValidation, field, trimmed)
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", fmt.Errorf("%w: %s contains invalid control characters", ErrValidation, field)
	}
	return trimmed, nil
}

// ParseMoneyToDecimalString parses a real-world monetary value into an exact NUMERIC(12,2) canonical string
// ("1250.50") using integer/*big.Int arithmetic only (never float64).
func ParseMoneyToDecimalString(raw string, format DecimalFormat) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if IsFormulaError(trimmed) {
		return "", fmt.Errorf("%w: monetary value contains formula error %q", ErrValidation, trimmed)
	}
	if scientificNotationRe.MatchString(trimmed) {
		return "", fmt.Errorf("%w: monetary value %q uses scientific notation", ErrValidation, trimmed)
	}

	// Strip common ES/LatAm currency symbols/codes and whitespace/NBSP (case-insensitive).
	s := strings.ToUpper(strings.ReplaceAll(trimmed, "\u00a0", ""))
	for _, sym := range []string{
		"U$S", "US$", "R$", "S/", "BS.",
		"USD", "EUR", "MXN", "COP", "ARS", "PEN", "CLP", "VES", "UYU", "CRC", "GTQ", "DOP", "BOB", "PYG", "HNL", "NIO", "BRL", "CAD", "GBP", "BS",
		"$", "€", "£", "₡", "₲",
	} {
		s = strings.ReplaceAll(s, sym, "")
	}
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") {
		return "", fmt.Errorf("%w: monetary value %q must be non-negative", ErrValidation, raw)
	}
	s = strings.TrimPrefix(s, "+")

	var decSep, grpSep byte
	switch format {
	case DecimalComma:
		decSep = ','
		grpSep = '.'
	default:
		decSep = '.'
		grpSep = ','
	}

	decIdx := strings.IndexByte(s, decSep)
	// Reject multiple decimal separators.
	if decIdx >= 0 && strings.IndexByte(s[decIdx+1:], decSep) >= 0 {
		return "", fmt.Errorf("%w: ambiguous monetary value %q for %s", ErrValidation, raw, format)
	}

	var wholePart, fracPart string
	if decIdx >= 0 {
		wholePart = s[:decIdx]
		fracPart = s[decIdx+1:]
	} else {
		wholePart = s
	}

	// Check for unexpected opposite separator in wholePart (must strictly be valid 3-digit grouping if present).
	if strings.IndexByte(wholePart, grpSep) >= 0 {
		if !groupedThousandsRe.MatchString(wholePart) {
			return "", fmt.Errorf("%w: invalid thousands separator in %q for %s", ErrValidation, raw, format)
		}
		// Reject e.g. "12.50" when format=comma_decimal (not 3-digit grouping, handled above because ".50" is 2 digits!).
		wholePart = strings.ReplaceAll(wholePart, string(grpSep), "")
	}
	if strings.ContainsAny(wholePart, "., ") {
		return "", fmt.Errorf("%w: invalid monetary integer part in %q", ErrValidation, raw)
	}
	if wholePart == "" {
		wholePart = "0"
	}
	for i := 0; i < len(wholePart); i++ {
		if wholePart[i] < '0' || wholePart[i] > '9' {
			return "", fmt.Errorf("%w: invalid monetary digit in %q", ErrValidation, raw)
		}
	}

	if fracPart == "" {
		fracPart = "00"
	} else {
		if len(fracPart) > 2 {
			return "", fmt.Errorf("%w: monetary value %q has more than 2 decimal places", ErrValidation, raw)
		}
		for i := 0; i < len(fracPart); i++ {
			if fracPart[i] < '0' || fracPart[i] > '9' {
				return "", fmt.Errorf("%w: invalid monetary fraction in %q", ErrValidation, raw)
			}
		}
		if len(fracPart) == 1 {
			fracPart += "0"
		}
	}

	wholeInt, ok := new(big.Int).SetString(wholePart, 10)
	if !ok {
		return "", fmt.Errorf("%w: invalid monetary amount %q", ErrValidation, raw)
	}
	// NUMERIC(12, 2) supports up to 9,999,999,999.99.
	maxWhole := big.NewInt(9999999999)
	if wholeInt.Cmp(maxWhole) > 0 {
		return "", fmt.Errorf("%w: monetary amount %q exceeds NUMERIC(12,2) maximum", ErrValidation, raw)
	}
	return wholeInt.String() + "." + fracPart, nil
}

// ParseCivilDate parses either an Excel serial number (respecting 1900 vs 1904 epoch)
// or a text date according to dateFormat (iso, dmy, mdy), returning canonical YYYY-MM-DD.
func ParseCivilDate(raw string, dateFormat DateFormat, isExcelSerial bool, use1904 bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if IsFormulaError(trimmed) {
		return "", fmt.Errorf("%w: date contains broken formula %q", ErrValidation, trimmed)
	}

	if isExcelSerial {
		serial, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(serial) || math.IsInf(serial, 0) || serial < 1 || serial > 2958465 {
			return "", fmt.Errorf("%w: invalid Excel date serial %q", ErrValidation, trimmed)
		}
		days := int(math.Floor(serial))
		var base time.Time
		if use1904 {
			base = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
			return base.AddDate(0, 0, days).Format("2006-01-02"), nil
		}
		// Excel 1900 epoch retains Lotus 1-2-3's intentional 1900-02-29 leap-year bug (serial 60).
		if days < 60 {
			base = time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
		} else {
			base = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
		}
		return base.AddDate(0, 0, days).Format("2006-01-02"), nil
	}

	if isoDateRe.MatchString(trimmed) {
		t, err := time.Parse("2006-01-02", trimmed)
		if err != nil {
			return "", fmt.Errorf("%w: invalid ISO date %q", ErrValidation, trimmed)
		}
		return t.Format("2006-01-02"), nil
	}

	// Support ISO RFC3339 timestamp prefixes (e.g. "2027-06-15T00:00:00Z").
	if len(trimmed) >= 10 && isoDateRe.MatchString(trimmed[:10]) && (trimmed[10] == 'T' || trimmed[10] == ' ') {
		t, err := time.Parse("2006-01-02", trimmed[:10])
		if err == nil {
			return t.Format("2006-01-02"), nil
		}
	}

	if m := slashOrDashDateRe.FindStringSubmatch(trimmed); m != nil {
		if dateFormat == DateFormatISO {
			return "", fmt.Errorf("%w: ambiguous date %q; use YYYY-MM-DD or set dateFormat to dmy or mdy", ErrValidation, trimmed)
		}
		p1, _ := strconv.Atoi(m[1])
		p2, _ := strconv.Atoi(m[2])
		yr, _ := strconv.Atoi(m[3])
		var month, day int
		if dateFormat == DateFormatDMY {
			day, month = p1, p2
		} else {
			month, day = p1, p2
		}
		if month < 1 || month > 12 || day < 1 || day > 31 || yr < 1900 || yr > 2200 {
			return "", fmt.Errorf("%w: invalid date %q for format %s", ErrValidation, trimmed, dateFormat)
		}
		t := time.Date(yr, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		if int(t.Month()) != month || t.Day() != day || t.Year() != yr {
			return "", fmt.Errorf("%w: nonexistent calendar date %q", ErrValidation, trimmed)
		}
		return t.Format("2006-01-02"), nil
	}

	return "", fmt.Errorf("%w: unrecognized date %q (expected YYYY-MM-DD)", ErrValidation, trimmed)
}

// IsHeuristicTotalRow detects spreadsheet summary footer rows ("TOTAL", "TOTAL GENERAL", "SUBTOTAL").
func IsHeuristicTotalRow(cells []string) bool {
	var nonEmpty []string
	var firstIdx = -1
	for i, c := range cells {
		t := strings.TrimSpace(c)
		if t != "" {
			if firstIdx < 0 {
				firstIdx = i
			}
			nonEmpty = append(nonEmpty, strings.ToUpper(t))
		}
	}
	if len(nonEmpty) == 0 {
		return false
	}
	first := nonEmpty[0]
	isExactFooter := first == "TOTAL" || first == "TOTAL GENERAL" || first == "SUBTOTAL" || first == "GRAN TOTAL" ||
		strings.HasPrefix(first, "TOTAL:")
	isTotalPrefix := strings.HasPrefix(first, "TOTAL ")
	if !isExactFooter && !isTotalPrefix {
		return false
	}
	if len(nonEmpty) == 1 {
		return true
	}
	// Require at least one subsequent numeric/currency summary cell so master items
	// named e.g. "Total Tools" or "Total Packaging" with SKU/category/unit are not skipped.
	for _, cell := range nonEmpty[1:] {
		if looksLikeSummaryNumber(cell) {
			return true
		}
	}
	return false
}

func looksLikeSummaryNumber(upperCell string) bool {
	cleaned := strings.ReplaceAll(upperCell, "\u00a0", "")
	for _, sym := range []string{"U$S", "US$", "R$", "S/", "BS.", "USD", "EUR", "MXN", "COP", "ARS", "PEN", "CLP", "VES", "UYU", "CRC", "BS", "$", "€", "£", "₡", "₲"} {
		cleaned = strings.ReplaceAll(cleaned, sym, "")
	}
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return false
	}
	digits := 0
	for i := 0; i < len(cleaned); i++ {
		ch := cleaned[i]
		switch {
		case ch >= '0' && ch <= '9':
			digits++
		case ch == '.' || ch == ',' || ch == '+' || ch == '-' || ch == ' ':
		default:
			return false
		}
	}
	return digits > 0
}
