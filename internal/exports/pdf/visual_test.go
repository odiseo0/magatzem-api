package pdf

import (
	"errors"
	"strings"
	"testing"

	"github.com/odiseo0/magatzem-api/internal/exports/domain"
)

func TestRenderVisualCatalogAndLabels(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	xss := `<script>alert(1)</script>`
	reqCat, err := r.BuildCatalogVisual(CatalogVisualDoc{
		Meta: HeaderFooterMeta{WorkspaceName: "WS", GeneratedAt: "2026-12-18"},
		Items: []CatalogVisualItemInput{
			{
				SKU:           "00458",
				Barcode:       "7591234567890",
				Name:          "Guantes " + xss,
				Category:      "EPI",
				ItemKind:      "consumable",
				BaseUnit:      "box",
				QtyOnHand:     42,
				UnitPrice:     "12.50",
				Currency:      "EUR",
				PhotoBytes:    []byte("RIFFmockwebp"),
				PhotoMimeType: "image/webp",
			},
			{
				SKU:       "00459",
				Name:      "Sin foto",
				Category:  "General",
				ItemKind:  "consumable",
				BaseUnit:  "unit",
				QtyOnHand: 5,
			},
		},
	}, false)
	if err != nil {
		t.Fatalf("BuildCatalogVisual: %v", err)
	}
	if len(reqCat.Assets) != 1 || string(reqCat.Assets["img_0001.webp"]) != "RIFFmockwebp" {
		t.Fatalf("unexpected catalog local assets: %+v", reqCat.Assets)
	}
	catHTML := string(reqCat.IndexHTML)
	if !strings.Contains(catHTML, `src="img_0001.webp"`) {
		t.Fatal("catalog HTML missing local multipart img_0001.webp reference")
	}
	if strings.Contains(catHTML, "<script>") || !strings.Contains(catHTML, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("catalog HTML failed to escape XSS payload")
	}
	if strings.Contains(strings.ToLower(catHTML), "http://") || strings.Contains(strings.ToLower(catHTML), "https://") {
		t.Fatal("catalog HTML must not contain external URLs")
	}

	// Unsupported photo MIME is rejected.
	if _, err := r.BuildCatalogVisual(CatalogVisualDoc{
		Items: []CatalogVisualItemInput{{SKU: "X", PhotoBytes: []byte("<svg/>"), PhotoMimeType: "image/svg+xml"}},
	}, false); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for image/svg+xml photo, got %v", err)
	}

	// Labels: thermal & grid presets with inline QR + Code128 SVGs and escaped titles.
	for _, preset := range []domain.LabelPreset{
		domain.LabelPresetA4Grid,
		domain.LabelPresetLetterGrid,
		domain.LabelPresetThermal50x30,
		domain.LabelPresetThermal100x50,
	} {
		reqLbl, err := r.BuildLabels(preset, []LabelSpec{
			{
				Title:        "Estante " + xss,
				Subtitle:     "Zona A",
				CodeText:     "SKU: 00458",
				QRPayload:    "itm_019b2b00-1111-7000-8000-000000000001",
				BarcodeValue: "00458",
			},
		}, true)
		if err != nil {
			t.Fatalf("BuildLabels(%s): %v", preset, err)
		}
		lblHTML := string(reqLbl.IndexHTML)
		if !strings.Contains(lblHTML, "<svg ") || !strings.Contains(lblHTML, "</svg>") {
			t.Fatalf("labels(%s) missing inline <svg>", preset)
		}
		if strings.Contains(lblHTML, "<script>") || !strings.Contains(lblHTML, "&lt;script&gt;alert(1)&lt;/script&gt;") {
			t.Fatalf("labels(%s) failed XSS escape", preset)
		}
	}

	// Non-ASCII BarcodeValue (e.g. CAÑÓN-01) must omit Code128 gracefully without failing QR rendering.
	nonASCIIReq, err := r.BuildLabels(domain.LabelPresetA4Grid, []LabelSpec{
		{
			Title:        "Cañón Térmico",
			Subtitle:     "Pasillo 1",
			CodeText:     "SKU: CAÑÓN-01",
			QRPayload:    "itm_019b2b00-1111-7000-8000-000000000002",
			BarcodeValue: "CAÑÓN-01",
		},
	}, false)
	if err != nil {
		t.Fatalf("BuildLabels with non-ASCII barcode failed: %v", err)
	}
	if !strings.Contains(string(nonASCIIReq.IndexHTML), "<svg ") || !strings.Contains(string(nonASCIIReq.IndexHTML), "SKU: CAÑÓN-01") {
		t.Fatalf("expected QR SVG and printed CodeText for non-ASCII label")
	}
}
