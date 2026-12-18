package reader

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/charmap"
)

func TestParseXLSX1904HiddenSheetsMergesAndErrorReport(t *testing.T) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	// Hidden sheet must be ignored by default (create Catalogo and make it active before hiding AuxHidden).
	_ = f.SetSheetName("Sheet1", "AuxHidden")
	catIdx, _ := f.NewSheet("Catalogo")
	f.SetActiveSheet(catIdx)
	if err := f.SetSheetVisible("AuxHidden", false); err != nil {
		t.Fatalf("SetSheetVisible: %v", err)
	}
	use1904 := true
	if err := f.SetWorkbookProps(&excelize.WorkbookPropsOptions{Date1904: &use1904}); err != nil {
		t.Fatalf("SetWorkbookProps: %v", err)
	}

	// Title banner with merged cells on row 1, actual headers on row 2.
	_ = f.SetCellStr("Catalogo", "A1", "Plantilla Cliente")
	_ = f.MergeCell("Catalogo", "A1", "C1")
	_ = f.SetCellStr("Catalogo", "A2", "sku")
	_ = f.SetCellStr("Catalogo", "B2", "expires_at")
	_ = f.SetCellStr("Catalogo", "C2", "name")

	_ = f.SetCellStr("Catalogo", "A3", "00458")
	_ = f.SetCellValue("Catalogo", "B3", 46374) // serial date in 1904 workbook
	_ = f.SetCellStr("Catalogo", "C3", "Reactivo A")

	_ = f.SetCellStr("Catalogo", "A4", "TOTAL GENERAL")
	_ = f.SetCellStr("Catalogo", "C4", "999")

	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("WriteToBuffer: %v", err)
	}

	ds, err := Parse(domain.FormatXLSX, buf.Bytes(), ParseOptions{})
	if err != nil {
		t.Fatalf("Parse xlsx: %v", err)
	}
	if !ds.Preview.Date1904 {
		t.Fatal("expected Date1904=true")
	}
	if len(ds.Preview.VisibleSheets) != 1 || ds.Preview.SelectedSheet != "Catalogo" {
		t.Fatalf("unexpected visible sheets: %+v selected=%q", ds.Preview.VisibleSheets, ds.Preview.SelectedSheet)
	}
	if ds.Preview.HeaderRow != 2 {
		t.Fatalf("HeaderRow = %d, want 2", ds.Preview.HeaderRow)
	}
	if len(ds.Rows) != 1 {
		t.Fatalf("len(Rows) = %d, want 1 (TOTAL GENERAL skipped)", len(ds.Rows))
	}
	if ds.Rows[0].Values["sku"] != "00458" || ds.Rows[0].Values["expires_at"] != "46374" {
		t.Fatalf("unexpected row 0 values: %+v", ds.Rows[0].Values)
	}
	if len(ds.Preview.Warnings) < 2 {
		t.Fatalf("expected 1904 + merged-cell/total warnings, got %+v", ds.Preview.Warnings)
	}

	// Generate error_report.xlsx and check Formula Injection neutralization.
	errReport, err := GenerateErrorReportXLSX(ds.Preview.Headers, []FailedRow{
		{
			RowNumber: 3,
			RawCells:  []string{"00458", "46374", "=HYPERLINK(\"http://evil\",\"bad\")"},
			Errors:    []string{"scientific notation", "missing batch"},
		},
	})
	if err != nil {
		t.Fatalf("GenerateErrorReportXLSX: %v", err)
	}
	ef, err := excelize.OpenReader(bytes.NewReader(errReport))
	if err != nil {
		t.Fatalf("OpenReader error_report: %v", err)
	}
	defer func() { _ = ef.Close() }()
	cellVal, _ := ef.GetCellValue("errors", "D2")
	if !strings.HasPrefix(cellVal, "'=HYPERLINK") {
		t.Fatalf("error_report cell D2 = %q, want formula injection neutralized", cellVal)
	}
	errReason, _ := ef.GetCellValue("errors", "E2")
	if !strings.Contains(errReason, "missing batch") {
		t.Fatalf("error_report E2 = %q", errReason)
	}
}

func TestParseXLSXRejectsZipBombAndCSVWindows1252(t *testing.T) {
	// Build a minimal valid ZIP exceeding maxUnzipXMLSizeBytes (32 MiB uncompressed XML) to test Zip Bomb rejection.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatalf("zip Create: %v", err)
	}
	// Write 33 MiB of spaces inside XML (highly compressible, tiny compressed payload).
	chunk := bytes.Repeat([]byte(" "), 1<<20)
	for i := 0; i < 33; i++ {
		if _, err := w.Write(chunk); err != nil {
			t.Fatalf("zip Write: %v", err)
		}
	}
	_ = zw.Close()

	if _, err := Parse(domain.FormatXLSX, zipBuf.Bytes(), ParseOptions{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation rejecting >32MiB uncompressed XML Zip Bomb, got %v", err)
	}

	// CSV in Windows-1252 with semicolon delimiter.
	cp1252, err := charmap.Windows1252.NewEncoder().Bytes([]byte("sku;nombre;precio\n001;Estantería Pequeña;1.250,50\n"))
	if err != nil {
		t.Fatalf("encode cp1252: %v", err)
	}
	ds, err := Parse(domain.FormatCSV, cp1252, ParseOptions{})
	if err != nil {
		t.Fatalf("Parse csv cp1252: %v", err)
	}
	if ds.Preview.EncodingUsed != "windows-1252" || ds.Preview.DelimiterUsed != ";" {
		t.Fatalf("unexpected CSV preview: %+v", ds.Preview)
	}
	if len(ds.Rows) != 1 || ds.Rows[0].Values["nombre"] != "Estantería Pequeña" {
		t.Fatalf("unexpected CSV rows: %+v", ds.Rows)
	}
}
