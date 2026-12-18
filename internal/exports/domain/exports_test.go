package domain

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"
)

func TestSanitizeSpreadsheetCellOWASP(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"Guantes Nitrilo", "Guantes Nitrilo"},
		{"7591234567890", "7591234567890"},
		{"=HYPERLINK(\"http://evil\",\"click\")", "'=HYPERLINK(\"http://evil\",\"click\")"},
		{"+cmd|' /C calc'!A0", "'+cmd|' /C calc'!A0"},
		{"-1+1", "'-1+1"},
		{"@SUM(1+1)", "'@SUM(1+1)"},
		{"\t=1+1", "'\t=1+1"},
		{"\r=1+1", "'\r=1+1"},
		{"  =1+1", "'  =1+1"},
		{"   +2", "'   +2"},
	}
	for _, tc := range cases {
		if got := SanitizeSpreadsheetCell(tc.in); got != tc.want {
			t.Errorf("SanitizeSpreadsheetCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatAndParseCentsExact(t *testing.T) {
	if got := FormatCents(0); got != "0.00" {
		t.Fatalf("FormatCents(0) = %q", got)
	}
	if got := FormatCents(125050); got != "1250.50" {
		t.Fatalf("FormatCents(125050) = %q", got)
	}
	if got := FormatCents(-4205); got != "-42.05" {
		t.Fatalf("FormatCents(-4205) = %q", got)
	}

	cents, err := ParseDecimalToCents("1250.5")
	if err != nil || cents != 125050 {
		t.Fatalf("ParseDecimalToCents(1250.5) = (%d, %v)", cents, err)
	}
	if _, err := ParseDecimalToCents("12.345"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for 3 fractional digits, got %v", err)
	}
}

func TestReportKindRBACAndFormats(t *testing.T) {
	if !ReportWeeklyKPIs.RequiresAnalyticsRead() || !ReportABCClassification.RequiresAnalyticsRead() || !ReportReplenishment.RequiresAnalyticsRead() {
		t.Fatal("analytical reports must require analytics_read")
	}
	if ReportInventoryStock.RequiresAnalyticsRead() || ReportKardexMovements.RequiresAnalyticsRead() || ReportCatalogVisual.RequiresAnalyticsRead() {
		t.Fatal("operational reports must not require analytics_read")
	}
	if !ReportCatalogVisual.SupportsFormat(FormatPDF) || ReportCatalogVisual.SupportsFormat(FormatXLSX) || ReportCatalogVisual.SupportsFormat(FormatCSV) {
		t.Fatal("catalog_visual must support pdf only")
	}
}

func TestGenerateSVGsValidXML(t *testing.T) {
	bcSVG, err := GenerateCode128SVG("SKU-00458-AZ")
	if err != nil {
		t.Fatalf("GenerateCode128SVG: %v", err)
	}
	if !strings.HasPrefix(bcSVG, "<svg ") || !strings.HasSuffix(bcSVG, "</svg>") {
		t.Fatalf("unexpected Code128 SVG wrapper: %s", bcSVG)
	}
	var parsedBC any
	if err := xml.Unmarshal([]byte(bcSVG), &parsedBC); err != nil {
		t.Fatalf("invalid Code128 XML: %v", err)
	}
	if _, err := GenerateCode128SVG("SKU\nINJECT"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for control char in Code128, got %v", err)
	}

	// Test Version 1..10 QR payloads.
	for _, payload := range []string{
		"itm_019b2b00",
		"https://magatzem.app/q/019b2b00-1111-7000-8000-000000000001?src=thermal_label&v=1",
		strings.Repeat("A123456789", 18),
	} {
		qrSVG, err := GenerateQRSVG(payload)
		if err != nil {
			t.Fatalf("GenerateQRSVG(%d bytes): %v", len(payload), err)
		}
		var parsedQR any
		if err := xml.Unmarshal([]byte(qrSVG), &parsedQR); err != nil {
			t.Fatalf("invalid QR XML: %v", err)
		}
	}
	if _, err := GenerateQRSVG(""); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for empty QR payload, got %v", err)
	}

	// Verify ISO/IEC 18004 format-info Copy 1 == Copy 2 and timing patterns remain intact.
	mat := make([][]bool, 21)
	for r := range mat {
		mat[r] = make([]bool, 21)
	}
	for i := 8; i < 13; i++ {
		dark := i%2 == 0
		mat[6][i] = dark
		mat[i][6] = dark
	}
	applyQRFormatInfo(mat, 3)
	if !mat[6][8] || !mat[8][6] {
		t.Fatalf("format info overwrote timing pattern at (6,8)=%v (8,6)=%v", mat[6][8], mat[8][6])
	}
	copy1 := []bool{
		mat[0][8], mat[1][8], mat[2][8], mat[3][8], mat[4][8], mat[5][8], mat[7][8],
		mat[8][8],
		mat[8][7], mat[8][5], mat[8][4], mat[8][3], mat[8][2], mat[8][1], mat[8][0],
	}
	copy2 := []bool{
		mat[8][20], mat[8][19], mat[8][18], mat[8][17], mat[8][16], mat[8][15], mat[8][14],
		mat[8][13],
		mat[14][8], mat[15][8], mat[16][8], mat[17][8], mat[18][8], mat[19][8], mat[20][8],
	}
	for i := 0; i < 15; i++ {
		if copy1[i] != copy2[i] {
			t.Fatalf("QR format info Copy 1 != Copy 2 at bit %d: %v vs %v", i, copy1[i], copy2[i])
		}
	}
}
