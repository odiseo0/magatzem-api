package excel

import (
	"bytes"
	"strings"
	"testing"

	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	"github.com/xuri/excelize/v2"
)

func TestWriteWorkbookStreamAndFormulaInjection(t *testing.T) {
	raw, err := WriteWorkbookStream(SheetSpec{
		Name: "Stock",
		Columns: []ColumnSpec{
			{Header: "sku", Width: 18, IsTextCode: true},
			{Header: "name", Width: 24},
			{Header: "qty", Width: 12},
			{Header: "unit_cost", Width: 14, IsTextCode: true},
		},
		Rows: [][]CellValue{
			{
				CodeCell("00458"),
				TextCell(`=HYPERLINK("http://evil.example","Click")`),
				IntCell(25),
				MoneyCell(125050),
			},
			{
				CodeCell("7591234567890"),
				TextCell("  +cmd|' /C calc'!A0"),
				IntCell(-5),
				MoneyCell(0),
			},
		},
	})
	if err != nil {
		t.Fatalf("WriteWorkbookStream: %v", err)
	}

	f, err := excelize.OpenReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	defer func() { _ = f.Close() }()

	sku1, err := f.GetCellValue("Stock", "A2")
	if err != nil || sku1 != "00458" {
		t.Fatalf("A2 = %q err=%v, want 00458", sku1, err)
	}
	ean, err := f.GetCellValue("Stock", "A3")
	if err != nil || ean != "7591234567890" {
		t.Fatalf("A3 = %q err=%v, want 7591234567890", ean, err)
	}
	name1, err := f.GetCellValue("Stock", "B2")
	if err != nil || !strings.HasPrefix(name1, "'=") {
		t.Fatalf("B2 = %q err=%v, want OWASP single-quote prefix", name1, err)
	}
	name2, err := f.GetCellValue("Stock", "B3")
	if err != nil || !strings.HasPrefix(name2, "'  +") {
		t.Fatalf("B3 = %q err=%v, want OWASP single-quote prefix", name2, err)
	}
	cost1, err := f.GetCellValue("Stock", "D2")
	if err != nil || cost1 != "1250.50" {
		t.Fatalf("D2 = %q err=%v, want 1250.50", cost1, err)
	}

	styleID, err := f.GetCellStyle("Stock", "A2")
	if err != nil {
		t.Fatalf("GetCellStyle A2: %v", err)
	}
	style, err := f.GetStyle(styleID)
	if err != nil || style.NumFmt != 49 {
		t.Fatalf("expected NumFmt=49 (@) on A2, got %+v err=%v", style, err)
	}
}

func TestWriteCSVUTF8BOMAndSanitization(t *testing.T) {
	raw, err := WriteCSV(
		[]string{"sku", "nombre", "delta", "notas"},
		[][]CSVCell{
			{
				{Value: "00458"},
				{Value: "Guantes Estériles España"},
				{Value: "-5", Numeric: true},
				{Value: "=1+1"},
			},
			{
				{Value: "SKU-2"},
				{Value: "@SUM(A1:A2)"},
				{Value: "+10+20", Numeric: true}, // invalid numeric -> sanitized!
				{Value: "\t=cmd"},
			},
		},
		';',
	)
	if err != nil {
		t.Fatalf("WriteCSV: %v", err)
	}
	if !bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("expected UTF-8 BOM prefix on CSV")
	}
	text := string(raw[3:])
	if !strings.Contains(text, "Guantes Estériles España;-5;'=1+1") {
		t.Fatalf("unexpected CSV row 1: %q", text)
	}
	if !strings.Contains(text, "'@SUM(A1:A2);'+10+20;'\t=cmd") {
		t.Fatalf("unexpected CSV row 2 sanitization: %q", text)
	}
}

func TestGenerateAllImportTemplates(t *testing.T) {
	entities := []domain.TemplateEntity{
		domain.TemplateLocations,
		domain.TemplateSuppliers,
		domain.TemplateItems,
		domain.TemplateItemUOMs,
		domain.TemplateRFIDTags,
		domain.TemplateInitialStock,
	}
	for _, entity := range entities {
		raw, err := GenerateImportTemplate(entity)
		if err != nil {
			t.Fatalf("GenerateImportTemplate(%s): %v", entity, err)
		}
		f, err := excelize.OpenReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("OpenReader(%s): %v", entity, err)
		}
		panes, err := f.GetPanes("data")
		if err != nil || !panes.Freeze || panes.YSplit != 1 {
			t.Fatalf("template %s missing frozen header pane: panes=%+v err=%v", entity, panes, err)
		}
		if entity == domain.TemplateItems {
			dvs, err := f.GetDataValidations("data")
			if err != nil || len(dvs) < 4 {
				t.Fatalf("items template expected >= 4 data validations, got %d err=%v", len(dvs), err)
			}
			// Column A (sku) and B (barcode) must have Text (@) NumFmt=49.
			for _, cell := range []string{"A2", "B2"} {
				sid, err := f.GetCellStyle("data", cell)
				if err != nil {
					t.Fatalf("GetCellStyle(%s): %v", cell, err)
				}
				st, err := f.GetStyle(sid)
				if err != nil || st.NumFmt != 49 {
					t.Fatalf("items template %s NumFmt=%d, want 49 (@)", cell, st.NumFmt)
				}
			}
		}
		_ = f.Close()
	}

	if _, err := GenerateImportTemplate("unknown"); err == nil {
		t.Fatal("expected error for unknown template entity")
	}
}
