package pdf

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"time"

	platformpdf "github.com/odiseo0/magatzem-api/internal/platform/pdf"
)

//go:embed templates/*.html
var templatesFS embed.FS

// Renderer compiles embedded html/template documents into Gotenberg v8 RenderHTMLRequest payloads.
type Renderer struct {
	tpl *template.Template
}

// NewRenderer parses all embedded PDF HTML templates.
func NewRenderer() (*Renderer, error) {
	tpl, err := template.ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse embedded pdf templates: %w", err)
	}
	return &Renderer{tpl: tpl}, nil
}

// HeaderFooterMeta carries shared header/footer metadata rendered on every PDF page.
type HeaderFooterMeta struct {
	WorkspaceName string
	DocTitle      string
	GeneratedAt   string
}

// RestockOrderLineDoc describes one item line in a formal Restock Order PDF.
type RestockOrderLineDoc struct {
	SKU          string
	ItemName     string
	LocationName string
	RequestedQty int
	ReceivedQty  int
	UnitCost     string
	LineTotal    string
}

// RestockOrderDoc describes the Restock Order PDF template model.
type RestockOrderDoc struct {
	Meta           HeaderFooterMeta
	OrderID        string
	Status         string
	SupplierName   string
	SupplierPhone  string
	SupplierEmail  string
	OrderedAt      string
	BlindReceiving bool
	Currency       string
	TotalAmount    string
	Notes          string
	Items          []RestockOrderLineDoc
}

// KardexRowDoc describes a Kardex movement row in a Kardex PDF.
type KardexRowDoc struct {
	OccurredAt    string
	SKU           string
	ItemName      string
	LocationCode  string
	BatchCode     string
	MovementKind  string
	CaptureMethod string
	QtyDelta      int
	QtyBefore     int
	QtyAfter      int
	UnitCost      string
	Reason        string
}

// KardexDoc describes the Kardex PDF template model.
type KardexDoc struct {
	Meta       HeaderFooterMeta
	RangeLabel string
	Rows       []KardexRowDoc
}

// CycleCountLineDoc describes one line in a Cycle Count PDF.
type CycleCountLineDoc struct {
	SKU          string
	ItemName     string
	LocationCode string
	SystemQty    int
	CountedQty   int
	Delta        int
	Resolution   string
}

// CycleCountDoc describes the Cycle Count PDF template model.
type CycleCountDoc struct {
	Meta         HeaderFooterMeta
	CycleCountID string
	Status       string
	ABCScope     string
	LocationName string
	CompletedAt  string
	Lines        []CycleCountLineDoc
}

// ABCRowDoc describes one row in the ABC classification table.
type ABCRowDoc struct {
	Class            string
	SKU              string
	ItemName         string
	ConsumptionQty   int
	ConsumptionValue string
	CumulativePct    string
}

// ReplenishmentRowDoc describes one row in the ROP/EOQ table.
type ReplenishmentRowDoc struct {
	SKU          string
	ItemName     string
	Category     string
	QtyAvailable int
	SuggestedROP int
	SuggestedEOQ string
}

// WeeklyKPIsDoc describes the Weekly Executive KPIs + ABC + ROP/EOQ PDF model.
type WeeklyKPIsDoc struct {
	Meta                  HeaderFooterMeta
	WindowDays            int
	Currency              string
	DOHDays               string
	CategoryAStockoutPct  string
	DeadStockSKUs         int
	DeadStockValue        string
	GMROI                 string
	ABCRows               []ABCRowDoc
	ReplenishmentRows     []ReplenishmentRowDoc
}

// InventoryStockRowDoc describes one row in the Inventory + FEFO batches PDF report.
type InventoryStockRowDoc struct {
	SKU          string
	ItemName     string
	ItemKind     string
	Category     string
	LocationCode string
	Qty          int
	BatchCode    string
	ExpiresAt    string
	BatchStatus  string
	UnitCost     string
}

// InventoryStockDoc describes the Inventory + FEFO PDF template model.
type InventoryStockDoc struct {
	Meta HeaderFooterMeta
	Rows []InventoryStockRowDoc
}

func (r *Renderer) renderDoc(templateName string, data any, meta HeaderFooterMeta, landscape bool, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if r == nil || r.tpl == nil {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("pdf template renderer is not initialized")
	}
	if meta.GeneratedAt == "" {
		meta.GeneratedAt = time.Now().UTC().Format("2006-01-02 15:04 UTC")
	}

	var indexBuf, hdrBuf, ftrBuf bytes.Buffer
	if err := r.tpl.ExecuteTemplate(&indexBuf, templateName, data); err != nil {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("render %s: %w", templateName, err)
	}
	if err := r.tpl.ExecuteTemplate(&hdrBuf, "header.html", meta); err != nil {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("render header.html: %w", err)
	}
	if err := r.tpl.ExecuteTemplate(&ftrBuf, "footer.html", meta); err != nil {
		return platformpdf.RenderHTMLRequest{}, fmt.Errorf("render footer.html: %w", err)
	}

	return platformpdf.RenderHTMLRequest{
		IndexHTML:         indexBuf.Bytes(),
		HeaderHTML:        hdrBuf.Bytes(),
		FooterHTML:        ftrBuf.Bytes(),
		MarginTop:         "18mm",
		MarginBottom:      "18mm",
		MarginLeft:        "12mm",
		MarginRight:       "12mm",
		Landscape:         landscape,
		PreferCSSPageSize: true,
		PrintBackground:   true,
		Sync:              sync,
	}, nil
}

// BuildRestockOrder renders a formal Purchase/Restock Order PDF request.
func (r *Renderer) BuildRestockOrder(doc RestockOrderDoc, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if doc.Meta.DocTitle == "" {
		doc.Meta.DocTitle = "Orden de Reposición"
	}
	return r.renderDoc("restock_order.html", doc, doc.Meta, false, sync)
}

// BuildKardex renders a Kardex Movements PDF request.
func (r *Renderer) BuildKardex(doc KardexDoc, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if doc.Meta.DocTitle == "" {
		doc.Meta.DocTitle = "Kardex de Movimientos"
	}
	return r.renderDoc("kardex.html", doc, doc.Meta, true, sync)
}

// BuildCycleCount renders a Cycle Count sheet PDF request.
func (r *Renderer) BuildCycleCount(doc CycleCountDoc, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if doc.Meta.DocTitle == "" {
		doc.Meta.DocTitle = "Acta de Conteo Cíclico"
	}
	return r.renderDoc("cycle_count.html", doc, doc.Meta, false, sync)
}

// BuildWeeklyKPIs renders the Weekly Executive KPIs + ABC + ROP/EOQ PDF request.
func (r *Renderer) BuildWeeklyKPIs(doc WeeklyKPIsDoc, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if doc.Meta.DocTitle == "" {
		doc.Meta.DocTitle = "Reporte Ejecutivo Semanal"
	}
	return r.renderDoc("weekly_kpis.html", doc, doc.Meta, false, sync)
}

// BuildInventoryStock renders the Inventory + FEFO Batches PDF request.
func (r *Renderer) BuildInventoryStock(doc InventoryStockDoc, sync bool) (platformpdf.RenderHTMLRequest, error) {
	if doc.Meta.DocTitle == "" {
		doc.Meta.DocTitle = "Inventario y Lotes FEFO"
	}
	return r.renderDoc("inventory_stock.html", doc, doc.Meta, true, sync)
}
