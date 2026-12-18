package pdf

import (
	"strings"
	"testing"
)

func TestRenderOperationalTemplatesAndXSS(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	xssPayload := `<script>alert(1)</script><iframe src="http://169.254.169.254/latest/meta-data/"></iframe>`
	meta := HeaderFooterMeta{
		WorkspaceName: "Almacén " + xssPayload,
		GeneratedAt:   "2026-12-18 12:00 UTC",
	}

	assertSafeAndValid := func(name string, indexHTML, headerHTML, footerHTML []byte) {
		t.Helper()
		idx := string(indexHTML)
		hdr := string(headerHTML)
		ftr := string(footerHTML)

		for _, forbidden := range []string{"<script", "<iframe", `src="http://`, `src="https://`, `href="http://`, `url(http://`} {
			if strings.Contains(strings.ToLower(idx), forbidden) {
				t.Fatalf("%s index.html leaked unescaped %q", name, forbidden)
			}
			if strings.Contains(strings.ToLower(hdr), forbidden) {
				t.Fatalf("%s header.html leaked unescaped %q", name, forbidden)
			}
		}
		if !strings.Contains(idx, "&lt;script&gt;alert(1)&lt;/script&gt;") {
			t.Fatalf("%s index.html did not escape XSS payload", name)
		}
		if !strings.Contains(idx, "@page") || !strings.Contains(idx, "tabular-nums") || !strings.Contains(idx, "table-header-group") {
			t.Fatalf("%s index.html missing required CSS (@page, tabular-nums, table-header-group)", name)
		}
		if !strings.Contains(hdr, "font-size:9px") || !strings.Contains(ftr, "font-size:9px") {
			t.Fatalf("%s header/footer missing explicit font-size:9px", name)
		}
		if !strings.Contains(ftr, `class="pageNumber"`) || !strings.Contains(ftr, `class="totalPages"`) {
			t.Fatalf("%s footer missing pageNumber/totalPages", name)
		}
	}

	// Verify clean template baseline contains zero external http:// or https:// URLs.
	cleanReq, err := r.BuildRestockOrder(RestockOrderDoc{
		Meta:         HeaderFooterMeta{WorkspaceName: "WS", GeneratedAt: "2026-12-18"},
		OrderID:      "019b2b00-1111-7000-8000-000000000001",
		Status:       "sent",
		SupplierName: "Proveedor SA",
	}, true)
	if err != nil {
		t.Fatalf("clean BuildRestockOrder: %v", err)
	}
	for _, raw := range []string{string(cleanReq.IndexHTML), string(cleanReq.HeaderHTML), string(cleanReq.FooterHTML)} {
		lower := strings.ToLower(raw)
		if strings.Contains(lower, "http://") || strings.Contains(lower, "https://") || strings.Contains(lower, "<script") {
			t.Fatalf("clean template contains external URL or script tag")
		}
	}

	req1, err := r.BuildRestockOrder(RestockOrderDoc{
		Meta:          meta,
		OrderID:       "019b2b00-1111-7000-8000-000000000001",
		Status:        "sent",
		SupplierName:  "Proveedor " + xssPayload,
		OrderedAt:     "2026-12-18",
		Currency:      "EUR",
		TotalAmount:   "125.00",
		Notes:         "Urgente " + xssPayload,
		Items:         []RestockOrderLineDoc{{SKU: "00458", ItemName: "Guantes " + xssPayload, LocationName: "Estante A", RequestedQty: 10, UnitCost: "12.50", LineTotal: "125.00"}},
	}, true)
	if err != nil {
		t.Fatalf("BuildRestockOrder: %v", err)
	}
	assertSafeAndValid("restock_order", req1.IndexHTML, req1.HeaderHTML, req1.FooterHTML)

	req2, err := r.BuildKardex(KardexDoc{
		Meta:       meta,
		RangeLabel: "2026-12-01..2026-12-18",
		Rows:       []KardexRowDoc{{OccurredAt: "2026-12-18", SKU: "00458", ItemName: xssPayload, LocationCode: "A1", MovementKind: "purchase_in", CaptureMethod: "manual", QtyDelta: 10, QtyBefore: 0, QtyAfter: 10, Reason: xssPayload}},
	}, false)
	if err != nil {
		t.Fatalf("BuildKardex: %v", err)
	}
	assertSafeAndValid("kardex", req2.IndexHTML, req2.HeaderHTML, req2.FooterHTML)

	req3, err := r.BuildCycleCount(CycleCountDoc{
		Meta:         meta,
		CycleCountID: "019b2b00-2222-7000-8000-000000000002",
		Status:       "completed",
		ABCScope:     "A",
		LocationName: "Almacén Central",
		CompletedAt:  "2026-12-18",
		Lines:        []CycleCountLineDoc{{SKU: "00458", ItemName: xssPayload, LocationCode: "A1", SystemQty: 10, CountedQty: 9, Delta: -1, Resolution: "adjusted"}},
	}, true)
	if err != nil {
		t.Fatalf("BuildCycleCount: %v", err)
	}
	assertSafeAndValid("cycle_count", req3.IndexHTML, req3.HeaderHTML, req3.FooterHTML)

	req4, err := r.BuildWeeklyKPIs(WeeklyKPIsDoc{
		Meta:                 meta,
		WindowDays:           30,
		Currency:             "USD",
		DOHDays:              "18.5",
		CategoryAStockoutPct: "2.1",
		DeadStockSKUs:        3,
		DeadStockValue:       "450.00",
		GMROI:                "2.40",
		ABCRows:              []ABCRowDoc{{Class: "A", SKU: "00458", ItemName: xssPayload, ConsumptionQty: 50, ConsumptionValue: "500.00", CumulativePct: "80.0"}},
		ReplenishmentRows:    []ReplenishmentRowDoc{{SKU: "00458", ItemName: xssPayload, Category: "Lab", QtyAvailable: 5, SuggestedROP: 12, SuggestedEOQ: "30"}},
	}, true)
	if err != nil {
		t.Fatalf("BuildWeeklyKPIs: %v", err)
	}
	assertSafeAndValid("weekly_kpis", req4.IndexHTML, req4.HeaderHTML, req4.FooterHTML)

	req5, err := r.BuildInventoryStock(InventoryStockDoc{
		Meta: meta,
		Rows: []InventoryStockRowDoc{{SKU: "00458", ItemName: xssPayload, ItemKind: "expirable_consumable", Category: "Lab", LocationCode: "A1", Qty: 10, BatchCode: "L1", ExpiresAt: "2027-01-01", BatchStatus: "active", UnitCost: "5.00"}},
	}, false)
	if err != nil {
		t.Fatalf("BuildInventoryStock: %v", err)
	}
	assertSafeAndValid("inventory_stock", req5.IndexHTML, req5.HeaderHTML, req5.FooterHTML)
}
