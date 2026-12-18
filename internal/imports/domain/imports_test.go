package domain

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
)

func TestValidateMagicBytesAndEncodings(t *testing.T) {
	if err := ValidateMagicBytes(FormatXLSX, []byte{0x50, 0x4B, 0x03, 0x04, 0x14}); err != nil {
		t.Fatalf("valid xlsx magic failed: %v", err)
	}
	if err := ValidateMagicBytes(FormatXLSX, []byte("sku;name\n1;Box\n")); !errors.Is(err, ErrInvalidFileMagic) {
		t.Fatalf("forged xlsx magic err = %v, want ErrInvalidFileMagic", err)
	}
	if err := ValidateMagicBytes(FormatCSV, []byte{0x50, 0x4B, 0x03, 0x04}); !errors.Is(err, ErrInvalidFileMagic) {
		t.Fatalf("xlsx disguised as csv err = %v, want ErrInvalidFileMagic", err)
	}
	if err := ValidateMagicBytes(FormatCSV, []byte{'a', 0x00, 'b'}); !errors.Is(err, ErrInvalidFileMagic) {
		t.Fatalf("binary NUL csv err = %v, want ErrInvalidFileMagic", err)
	}

	// UTF-8 BOM stripping + delimiter autodetect.
	bomCSV := append([]byte{0xEF, 0xBB, 0xBF}, []byte("sku;nombre;precio\n00458;Estantería;1.250,50\n")...)
	text, enc, warns, err := DecodeCSVBytes(bomCSV)
	if err != nil || enc != "utf-8" || len(warns) != 0 || !strings.HasPrefix(text, "sku;") {
		t.Fatalf("DecodeCSVBytes UTF-8 BOM = (%q, %q, %v, %v)", text, enc, warns, err)
	}
	if delim := DetectCSVDelimiter(text); delim != ";" {
		t.Fatalf("DetectCSVDelimiter = %q, want ';'", delim)
	}

	// Windows-1252 (CP-1252) decoding preserves ñ and tildes with warning.
	cp1252Bytes, err := charmap.Windows1252.NewEncoder().Bytes([]byte("sku;nombre\n001;Café Estantería España\n"))
	if err != nil {
		t.Fatalf("encode cp1252: %v", err)
	}
	text1252, enc1252, warns1252, err := DecodeCSVBytes(cp1252Bytes)
	if err != nil || enc1252 != "windows-1252" || len(warns1252) == 0 || !strings.Contains(text1252, "Café Estantería España") {
		t.Fatalf("DecodeCSVBytes CP-1252 = (%q, %q, %v, %v)", text1252, enc1252, warns1252, err)
	}
}

func TestRealWorldESLatAmParsers(t *testing.T) {
	// 1. Scientific notation rejected on barcodes/SKUs; leading zeros preserved.
	if _, err := ValidateIdentifierCode("barcode", "7.59123E+12"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for scientific notation EAN-13, got %v", err)
	}
	if got, err := ValidateIdentifierCode("sku", "00458"); err != nil || got != "00458" {
		t.Fatalf("ValidateIdentifierCode leading zeros = (%q, %v)", got, err)
	}
	if _, err := ValidateIdentifierCode("sku", "#REF!"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for #REF!, got %v", err)
	}

	// 2. Exact money parsing without float64.
	if got, err := ParseMoneyToDecimalString("$ 1.250,50", DecimalComma); err != nil || got != "1250.50" {
		t.Fatalf("comma_decimal '$ 1.250,50' = (%q, %v)", got, err)
	}
	if got, err := ParseMoneyToDecimalString("1,250.5", DecimalDot); err != nil || got != "1250.50" {
		t.Fatalf("dot_decimal '1,250.5' = (%q, %v)", got, err)
	}
	if _, err := ParseMoneyToDecimalString("1.250,50", DecimalDot); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for comma money under dot_decimal, got %v", err)
	}
	if _, err := ParseMoneyToDecimalString("-5.00", DecimalDot); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for negative money, got %v", err)
	}
	if got, err := ParseMoneyToDecimalString("S/ 120.50", DecimalDot); err != nil || got != "120.50" {
		t.Fatalf("PEN symbol 'S/ 120.50' = (%q, %v)", got, err)
	}
	if got, err := ParseMoneyToDecimalString("R$ 1.250,50", DecimalComma); err != nil || got != "1250.50" {
		t.Fatalf("BRL symbol 'R$ 1.250,50' = (%q, %v)", got, err)
	}
	if got, err := ParseMoneyToDecimalString("u$s 99.90", DecimalDot); err != nil || got != "99.90" {
		t.Fatalf("UYU/ARS symbol 'u$s 99.90' = (%q, %v)", got, err)
	}
	if got, err := ParseMoneyToDecimalString("Bs. 45,00", DecimalComma); err != nil || got != "45.00" {
		t.Fatalf("VES/BOB symbol 'Bs. 45,00' = (%q, %v)", got, err)
	}

	// 3. Dates: 1900 vs 1904 Excel serials + ambiguous 05/06/2026.
	d1900, err := ParseCivilDate("46374", DateFormatISO, true, false)
	if err != nil {
		t.Fatalf("1900 serial failed: %v", err)
	}
	d1904, err := ParseCivilDate("46374", DateFormatISO, true, true)
	if err != nil {
		t.Fatalf("1904 serial failed: %v", err)
	}
	if d1900 == d1904 {
		t.Fatalf("expected 1900 vs 1904 epoch dates to differ, both=%s", d1900)
	}
	if _, err := ParseCivilDate("05/06/2026", DateFormatISO, false, false); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for ambiguous 05/06/2026 under iso, got %v", err)
	}
	if dmy, err := ParseCivilDate("05/06/2026", DateFormatDMY, false, false); err != nil || dmy != "2026-06-05" {
		t.Fatalf("dmy 05/06/2026 = (%q, %v), want 2026-06-05", dmy, err)
	}
	if mdy, err := ParseCivilDate("05/06/2026", DateFormatMDY, false, false); err != nil || mdy != "2026-05-06" {
		t.Fatalf("mdy 05/06/2026 = (%q, %v), want 2026-05-06", mdy, err)
	}

	// 4. Heuristic TOTAL row + Synonym auto-mapping (custom_attributes opt-in only).
	if !IsHeuristicTotalRow([]string{"TOTAL GENERAL", "", "1500"}) {
		t.Fatal("expected TOTAL GENERAL detected as heuristic total row")
	}
	if IsHeuristicTotalRow([]string{"Total Tools", "TT-001", "Packaging", "unit"}) {
		t.Fatal("must not treat master row 'Total Tools' with non-numeric columns as heuristic total row")
	}
	if !IsHeuristicTotalRow([]string{"Total Categoría", "", "S/ 1,250.00"}) {
		t.Fatal("expected 'Total Categoría' + currency amount detected as heuristic total row")
	}
	mapping := SuggestMapping(EntityItems, []string{"Código de Barras", "Descripción", "Categoría", "Unidad Base", "Columna Desconocida"})
	if mapping["Código de Barras"] != "barcode" || mapping["Descripción"] != "name" || mapping["Unidad Base"] != "base_unit" {
		t.Fatalf("unexpected SuggestMapping: %+v", mapping)
	}
	if _, hasUnknown := mapping["Columna Desconocida"]; hasUnknown {
		t.Fatalf("unknown column must never auto-map to custom_attributes: %+v", mapping)
	}
	if !IsAllowedMappingTarget(EntityItems, "custom_attributes.lote_proveedor") {
		t.Fatal("explicit opt-in custom_attributes.<key> must be allowed on items")
	}
	if IsAllowedMappingTarget(EntityItems, "initial_qty") {
		t.Fatal("inline initial_qty must not be allowed on items")
	}
}
