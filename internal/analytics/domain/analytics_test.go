package domain

import (
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/google/uuid"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	return uuid.Must(uuid.NewV7())
}

func TestClassifyABC10SKUsAndEdgeCases(t *testing.T) {
	// 10 SKUs totaling 1000.00 (100000 cents):
	// Top 2: 500 + 300 = 800 (80% -> A)
	// Next 2: 100 + 50 = 150 (95% -> B)
	// Next 6: 20 + 10 + 8 + 6 + 4 + 2 = 50 (100% -> C)
	vals := []int64{50000, 30000, 10000, 5000, 2000, 1000, 800, 600, 400, 200}
	inputs := make([]ABCSKUInput, len(vals))
	for i, v := range vals {
		inputs[i] = ABCSKUInput{
			ItemID:                mustV7(t),
			Name:                  "SKU",
			Category:              "Cat",
			TotalOutflowQty:       10,
			ConsumptionValueCents: big.NewInt(v),
			CurrentQty:            5,
			MinStock:              2,
		}
	}

	res, err := ClassifyABC(90, "USD", inputs)
	if err != nil {
		t.Fatalf("ClassifyABC: %v", err)
	}
	if res.ClassACount != 2 || res.ClassBCount != 2 || res.ClassCCount != 6 {
		t.Fatalf("ABC counts = (%d,%d,%d), want (2,2,6)", res.ClassACount, res.ClassBCount, res.ClassCCount)
	}
	if res.TotalConsumptionValue != "1000.00" {
		t.Fatalf("TotalConsumptionValue = %q, want 1000.00", res.TotalConsumptionValue)
	}

	// Empty catalog -> 0 SKUs, no panic.
	emptyRes, err := ClassifyABC(180, "USD", nil)
	if err != nil || emptyRes.TotalSKUs != 0 || emptyRes.TotalConsumptionValue != "0.00" {
		t.Fatalf("unexpected empty ABC: %+v err=%v", emptyRes, err)
	}

	// Invalid windowDays rejected.
	if _, err := ClassifyABC(45, "USD", nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for windowDays=45, got %v", err)
	}
}

func TestWeeklyKPIsDivisionByZeroAndCostCoverage(t *testing.T) {
	// Zero COGS & zero inventory value -> DOH and GMROI must be nil, percentages 0.00.
	emptyKPIs, err := ComputeWeeklyKPIs(WeeklyKPIsInput{
		Currency:   "USD",
		WindowDays: 90,
	})
	if err != nil {
		t.Fatalf("ComputeWeeklyKPIs empty: %v", err)
	}
	if emptyKPIs.DaysOfInventoryOnHand != nil || emptyKPIs.GMROI != nil ||
		emptyKPIs.CategoryAStockoutPct != "0.00" || emptyKPIs.CostCoveragePct != "0.00" ||
		emptyKPIs.DeadStockValue != "0.00" {
		t.Fatalf("unexpected empty KPIs: %+v", emptyKPIs)
	}

	// Realistic values: InventoryValue = 1000.00, 90d COGS = 4500.00 (50.00/day -> DOH = 20.00),
	// Margin = 1500.00 (GMROI = 1.50), 2 of 4 active items have cost (50.00%), 1 of 2 Class A stockout (50.00%).
	kpis, err := ComputeWeeklyKPIs(WeeklyKPIsInput{
		Currency:               "USD",
		WindowDays:             90,
		TotalActiveItems:       4,
		ItemsWithCostCount:     2,
		InventoryValueCents:    big.NewInt(100000),
		WindowCOGSCents:        big.NewInt(450000),
		WindowGrossMarginCents: big.NewInt(150000),
		HasGMROIData:           true,
		DeadStockCount:         1,
		DeadStockValueCents:    big.NewInt(25000),
		ABCItems: []ABCSKUInput{
			{ItemID: mustV7(t), Name: "A1", ConsumptionValueCents: big.NewInt(50000), CurrentQty: 0, MinStock: 5},
			{ItemID: mustV7(t), Name: "A2", ConsumptionValueCents: big.NewInt(30000), CurrentQty: 10, MinStock: 5},
			{ItemID: mustV7(t), Name: "B1", ConsumptionValueCents: big.NewInt(15000), CurrentQty: 10, MinStock: 5},
			{ItemID: mustV7(t), Name: "C1", ConsumptionValueCents: big.NewInt(5000), CurrentQty: 10, MinStock: 5},
		},
	})
	if err != nil {
		t.Fatalf("ComputeWeeklyKPIs realistic: %v", err)
	}
	if kpis.DaysOfInventoryOnHand == nil || *kpis.DaysOfInventoryOnHand != "20.00" {
		t.Fatalf("DOH = %v, want 20.00", kpis.DaysOfInventoryOnHand)
	}
	if kpis.GMROI == nil || *kpis.GMROI != "1.50" {
		t.Fatalf("GMROI = %v, want 1.50", kpis.GMROI)
	}
	if kpis.CategoryAStockoutPct != "50.00" || kpis.CostCoveragePct != "50.00" || kpis.DeadStockValue != "250.00" {
		t.Fatalf("unexpected KPI fields: %+v", kpis)
	}
}

func TestReplenishmentROPEOQ(t *testing.T) {
	// Example: 5 units/day * (7 lead + 3 safety) = 50 ROP; or 5 * 7 + 15 safety = 50 (with 5/day, lead 7, safety 3 -> 50).
	orderCost := int64(2500) // $25.00
	holdCost := int64(500)   // $5.00/year
	recs := ComputeReplenishmentRecommendations([]ReplenishmentItemInput{
		{
			ItemID:                 mustV7(t),
			Name:                   "Item ROP+EOQ",
			TotalOutflowQty:        450, // 450 / 90 = 5/day -> D = 1825/year
			WindowDays:             90,
			LeadTimeDays:           7,
			SafetyStockDays:        3,
			OrderingCostCents:      &orderCost,
			HoldingCostAnnualCents: &holdCost,
		},
		{
			ItemID:          mustV7(t),
			Name:            "Item ROP only",
			TotalOutflowQty: 450,
			WindowDays:      90,
			LeadTimeDays:    7,
			SafetyStockDays: 3,
		},
	})
	if len(recs) != 2 {
		t.Fatalf("len=%d, want 2", len(recs))
	}
	if recs[0].RecommendedMinStock != 50 || recs[0].DailyConsumption != "5.00" {
		t.Fatalf("ROP mismatch: %+v", recs[0])
	}
	// sqrt(2 * 1825 * 2500 / 500) = sqrt(18250) = 135.09 -> ceil = 136
	if recs[0].RecommendedOrderQty == nil || *recs[0].RecommendedOrderQty != 136 {
		t.Fatalf("EOQ = %v, want 136", recs[0].RecommendedOrderQty)
	}
	if recs[1].RecommendedOrderQty != nil {
		t.Fatalf("expected nil EOQ when ordering/holding costs are missing, got %v", *recs[1].RecommendedOrderQty)
	}
}

func TestBigPrecisionAndLargeQuantities(t *testing.T) {
	// ParseBigCents handles aggregates beyond math.MaxInt64 without overflow.
	hugeRaw := "1000000000000000000.00" // 10^20 cents > math.MaxInt64 (~9.22e18)
	hugeCents, err := ParseBigCents(hugeRaw)
	if err != nil {
		t.Fatalf("ParseBigCents huge: %v", err)
	}
	if got := FormatBigCents(hugeCents); got != hugeRaw {
		t.Fatalf("FormatBigCents(huge) = %q, want %q", got, hugeRaw)
	}

	// FormatCents(math.MinInt64) must not overflow -math.MinInt64.
	if got := FormatCents(math.MinInt64); got != "-92233720368547758.08" {
		t.Fatalf("FormatCents(MinInt64) = %q, want -92233720368547758.08", got)
	}

	// ABC & WeeklyKPIs accept >MaxInt64 consumption/inventory sums and >MaxInt32 CurrentQty.
	largeQty := int64(math.MaxInt32) + 500
	abcRes, err := ClassifyABC(90, "USD", []ABCSKUInput{
		{
			ItemID:                mustV7(t),
			Name:                  "Mega SKU",
			Category:              "Bulk",
			TotalOutflowQty:       largeQty,
			ConsumptionValueCents: hugeCents,
			CurrentQty:            largeQty,
			MinStock:              10,
		},
	})
	if err != nil {
		t.Fatalf("ClassifyABC huge: %v", err)
	}
	if abcRes.TotalConsumptionValue != hugeRaw || abcRes.Items[0].CurrentQty != largeQty {
		t.Fatalf("unexpected large ABC: %+v item=%+v", abcRes, abcRes.Items[0])
	}

	kpis, err := ComputeWeeklyKPIs(WeeklyKPIsInput{
		Currency:               "USD",
		WindowDays:             90,
		TotalActiveItems:       1,
		ItemsWithCostCount:     1,
		InventoryValueCents:    new(big.Int).Set(hugeCents),
		WindowCOGSCents:        new(big.Int).Set(hugeCents),
		WindowGrossMarginCents: new(big.Int).Set(hugeCents),
		HasGMROIData:           true,
		DeadStockCount:         1,
		DeadStockValueCents:    new(big.Int).Set(hugeCents),
		ABCItems: []ABCSKUInput{
			{ItemID: mustV7(t), Name: "Mega SKU", ConsumptionValueCents: hugeCents, CurrentQty: largeQty, MinStock: 10},
		},
	})
	if err != nil {
		t.Fatalf("ComputeWeeklyKPIs huge: %v", err)
	}
	if kpis.GMROI == nil || *kpis.GMROI != "1.00" || kpis.DaysOfInventoryOnHand == nil || *kpis.DaysOfInventoryOnHand != "90.00" || kpis.DeadStockValue != hugeRaw {
		t.Fatalf("unexpected huge KPIs: %+v", kpis)
	}
}
