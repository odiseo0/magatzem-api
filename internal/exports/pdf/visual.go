package pdf

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"

	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	platformpdf "github.com/odiseo0/magatzem-api/internal/platform/pdf"
)

const (
	// MaxVisualImageBytes caps each individual product image embedded into a catalog PDF (5 MiB).
	MaxVisualImageBytes = 5 * 1024 * 1024
	// MaxVisualTotalAssetsBytes caps total local multipart image payload per catalog PDF (20 MiB).
	MaxVisualTotalAssetsBytes = 20 * 1024 * 1024
)

// CatalogVisualItemInput describes a catalog item and optional downloaded photo bytes.
type CatalogVisualItemInput struct {
	SKU            string
	Barcode        string
	Name           string
	Category       string
	ItemKind       string
	BaseUnit       string
	QtyOnHand      int
	UnitPrice      string
	Currency       string
	PhotoBytes     []byte
	PhotoMimeType  string
	LocalAssetName string
}

// CatalogVisualDoc describes a Sortly-style visual catalog PDF with local multipart photos.
type CatalogVisualDoc struct {
	Meta  HeaderFooterMeta
	Items []CatalogVisualItemInput
}

// BuildCatalogVisual renders catalog_visual.html and packages validated local photo attachments
// as relative multipart files (zero external HTTP requests from Chromium).
func (r *Renderer) BuildCatalogVisual(doc CatalogVisualDoc, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if doc.Meta.DocTitle == "" {
		doc.Meta.DocTitle = "Catálogo Visual"
	}
	assets := make(map[string][]byte)
	var totalAssetBytes int
	renderedItems := make([]CatalogVisualItemInput, len(doc.Items))
	for i, it := range doc.Items {
		renderedItems[i] = it
		renderedItems[i].LocalAssetName = ""
		if len(it.PhotoBytes) > 0 {
			if len(it.PhotoBytes) > MaxVisualImageBytes {
				return platformpdf.RenderHTMLRequest{}, fmt.Errorf("%w: photo for SKU %q exceeds %d bytes", domain.ErrValidation, it.SKU, MaxVisualImageBytes)
			}
			ext, ok := safeLocalImageExt(it.PhotoMimeType)
			if !ok {
				return platformpdf.RenderHTMLRequest{}, fmt.Errorf("%w: unsupported image mime %q for catalog PDF", domain.ErrValidation, it.PhotoMimeType)
			}
			totalAssetBytes += len(it.PhotoBytes)
			if totalAssetBytes > MaxVisualTotalAssetsBytes {
				return platformpdf.RenderHTMLRequest{}, fmt.Errorf("%w: total catalog photo payload exceeds %d bytes", domain.ErrValidation, MaxVisualTotalAssetsBytes)
			}
			filename := fmt.Sprintf("img_%04d.%s", i+1, ext)
			assets[filename] = it.PhotoBytes
			renderedItems[i].LocalAssetName = filename
		}
	}

	outDoc := CatalogVisualDoc{
		Meta:  doc.Meta,
		Items: renderedItems,
	}
	req, err := r.renderDoc("catalog_visual.html", outDoc, doc.Meta, false, sync)
	if err != nil {
		return platformpdf.RenderHTMLRequest{}, err
	}
	req.Assets = assets
	return req, nil
}

func safeLocalImageExt(mimeType string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch norm {
	case "image/jpeg":
		return "jpg", true
	case "image/png":
		return "png", true
	case "image/webp":
		return "webp", true
	default:
		return "", false
	}
}

// LabelSpec describes one label to render onto a sheet or thermal roll PDF.
type LabelSpec struct {
	Title        string
	Subtitle     string
	CodeText     string
	QRPayload    string
	BarcodeValue string
}

type renderedLabel struct {
	Title      string
	Subtitle   string
	CodeText   string
	QRSVG      template.HTML
	BarcodeSVG template.HTML
}

type labelsTemplateModel struct {
	Preset string
	Labels []renderedLabel
}

// BuildLabels renders an A4/Letter grid or thermal roll label sheet embedding inline vector QR and Code 128 SVGs.
func (r *Renderer) BuildLabels(preset domain.LabelPreset, labels []LabelSpec, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if r == nil || r.tpl == nil {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("pdf template renderer is not initialized")
	}
	if preset == "" {
		preset = domain.LabelPresetA4Grid
	}
	if !preset.Valid() {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("%w: unsupported label preset %q", domain.ErrValidation, preset)
	}
	if len(labels) == 0 {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("%w: at least one label is required", domain.ErrValidation)
	}
	if len(labels) > domain.MaxLabelItems {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("%w: at most %d labels per PDF request", domain.ErrValidation, domain.MaxLabelItems)
	}

	rendered := make([]renderedLabel, 0, len(labels))
	for _, lbl := range labels {
		qrSVG, err := domain.GenerateQRSVG(lbl.QRPayload)
		if err != nil {
			return platformpdf.RenderHTMLRequest{}, err
		}
		var bcSVG template.HTML
		if strings.TrimSpace(lbl.BarcodeValue) != "" {
			// Omit Code128 when the code contains non-ASCII/oversized characters while preserving QR + printed text.
			if rawBC, err := domain.GenerateCode128SVG(lbl.BarcodeValue); err == nil {
				// Safe because rawBC is generated deterministically by exports/domain with numeric bars only.
				bcSVG = template.HTML(rawBC)
			}
		}
		rendered = append(rendered, renderedLabel{
			Title:      lbl.Title,
			Subtitle:   lbl.Subtitle,
			CodeText:   lbl.CodeText,
			QRSVG:      template.HTML(qrSVG), // Safe: deterministic SVG generated by exports/domain.
			BarcodeSVG: bcSVG,
		})
	}

	var indexBuf bytes.Buffer
	if err := r.tpl.ExecuteTemplate(&indexBuf, "labels.html", labelsTemplateModel{
		Preset: string(preset),
		Labels: rendered,
	}); err != nil {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("render labels.html: %w", err)
	}

	margin := "10mm"
	if preset == domain.LabelPresetThermal50x30 {
		margin = "1.5mm"
	} else if preset == domain.LabelPresetThermal100x50 {
		margin = "2.5mm"
	}
	return platformpdf.RenderHTMLRequest{
		IndexHTML:         indexBuf.Bytes(),
		MarginTop:         margin,
		MarginBottom:      margin,
		MarginLeft:        margin,
		MarginRight:       margin,
		PreferCSSPageSize: true,
		PrintBackground:   true,
		Sync:              sync,
	}, nil
}
