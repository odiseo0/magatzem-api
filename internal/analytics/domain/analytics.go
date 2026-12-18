package domain

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"

	"github.com/google/uuid"
)

var ErrValidation = errors.New("analytics validation error")

// WeeklyKPIsInput provides exact integer/rational inputs for computing the 4 weekly KPIs.
type WeeklyKPIsInput struct {
	Currency               string
	WindowDays             int
	TotalActiveItems       int
	ItemsWithCostCount     int
	InventoryValueCents    *big.Int
	WindowCOGSCents        *big.Int
	WindowGrossMarginCents *big.Int
	HasGMROIData           bool
	DeadStockCount         int
	DeadStockValueCents    *big.Int
	ABCItems               []ABCSKUInput
}

// WeeklyKPIs holds the Monday executive dashboard metrics.
type WeeklyKPIs struct {
	Currency              string  `json:"currency"`
	DaysOfInventoryOnHand *string `json:"daysOfInventoryOnHand"`
	CategoryAStockoutPct  string  `json:"categoryAStockoutPct"`
	DeadStockCount        int     `json:"deadStockCount"`
	DeadStockValue        string  `json:"deadStockValue"`
	GMROI                 *string `json:"gmroi"`
	CostCoveragePct       string  `json:"costCoveragePct"`
}

// ReplenishmentItemInput holds exact demand, lead-time, and cost inputs for ROP/EOQ recommendations.
type ReplenishmentItemInput struct {
	ItemID                 uuid.UUID
	SKU                    *string
	Name                   string
	Category               string
	CurrentMinStock        int
	CurrentParLevel        int
	CurrentQty             int64
	TotalOutflowQty        int64
	WindowDays             int
	LeadTimeDays           int
	SafetyStockDays        int
	OrderingCostCents      *int64
	HoldingCostAnnualCents *int64
}

// ReplenishmentRecommendation compares recommended ROP/EOQ against configured item thresholds.
type ReplenishmentRecommendation struct {
	ItemID              uuid.UUID `json:"itemId"`
	SKU                 *string   `json:"sku,omitempty"`
	Name                string    `json:"name"`
	Category            string    `json:"category"`
	DailyConsumption    string    `json:"dailyConsumption"`
	LeadTimeDays        int       `json:"leadTimeDays"`
	SafetyStockDays     int       `json:"safetyStockDays"`
	CurrentMinStock     int       `json:"currentMinStock"`
	RecommendedMinStock int       `json:"recommendedMinStock"`
	CurrentParLevel     int       `json:"currentParLevel"`
	CurrentQty          int64     `json:"currentQty"`
	RecommendedOrderQty *int      `json:"recommendedOrderQty"`
}

// ComputeWeeklyKPIs computes DOH, Category A Stockout %, Dead Stock (>90d), GMROI, and costCoveragePct
// without float64 monetary arithmetic and with explicit division-by-zero guards.
func ComputeWeeklyKPIs(in WeeklyKPIsInput) (WeeklyKPIs, error) {
	windowDays := in.WindowDays
	if windowDays <= 0 {
		windowDays = 90
	}

	abcRes, err := ClassifyABC(windowDays, in.Currency, in.ABCItems)
	if err != nil && windowDays != 90 && windowDays != 180 {
		// Weekly KPIs may use a 30-90 day window; classify ABC at 90d if custom window.
		abcRes, err = ClassifyABC(90, in.Currency, in.ABCItems)
	}
	if err != nil {
		return WeeklyKPIs{}, err
	}

	var classATotal, classAStockout int
	for _, it := range abcRes.Items {
		if it.Class == ABCClassA {
			classATotal++
			if it.IsStockoutOrLowStock {
				classAStockout++
			}
		}
	}
	catAStockoutPct := "0.00"
	if classATotal > 0 {
		rat := new(big.Rat).Mul(big.NewRat(int64(classAStockout), int64(classATotal)), big.NewRat(100, 1))
		catAStockoutPct = FormatRat2(rat)
	}

	costCovPct := "0.00"
	if in.TotalActiveItems > 0 {
		rat := new(big.Rat).Mul(big.NewRat(int64(in.ItemsWithCostCount), int64(in.TotalActiveItems)), big.NewRat(100, 1))
		costCovPct = FormatRat2(rat)
	}

	invValue := orZeroBig(in.InventoryValueCents)
	cogs := orZeroBig(in.WindowCOGSCents)
	margin := orZeroBig(in.WindowGrossMarginCents)
	deadVal := orZeroBig(in.DeadStockValueCents)

	var dohPtr *string
	if cogs.Sign() > 0 && in.ItemsWithCostCount > 0 && invValue.Sign() >= 0 {
		// DOH = InventoryValue / (WindowCOGS / WindowDays) = (InventoryValue * WindowDays) / WindowCOGS
		dohRat := new(big.Rat).Mul(new(big.Rat).SetFrac(invValue, cogs), big.NewRat(int64(windowDays), 1))
		s := FormatRat2(dohRat)
		dohPtr = &s
	}

	var gmroiPtr *string
	if in.HasGMROIData && invValue.Sign() > 0 {
		gmroiRat := new(big.Rat).SetFrac(margin, invValue)
		s := FormatRat2(gmroiRat)
		gmroiPtr = &s
	}

	return WeeklyKPIs{
		Currency:              in.Currency,
		DaysOfInventoryOnHand: dohPtr,
		CategoryAStockoutPct:  catAStockoutPct,
		DeadStockCount:        in.DeadStockCount,
		DeadStockValue:        FormatBigCents(deadVal),
		GMROI:                 gmroiPtr,
		CostCoveragePct:       costCovPct,
	}, nil
}

// ComputeReplenishmentRecommendations computes ROP and optional EOQ recommendations for active SKUs.
func ComputeReplenishmentRecommendations(inputs []ReplenishmentItemInput) []ReplenishmentRecommendation {
	out := make([]ReplenishmentRecommendation, 0, len(inputs))
	for _, in := range inputs {
		windowDays := in.WindowDays
		if windowDays <= 0 {
			windowDays = 90
		}
		outflow := in.TotalOutflowQty
		if outflow < 0 {
			outflow = 0
		}

		// dailyConsumption = totalOutflowQty / windowDays
		dailyRat := big.NewRat(outflow, int64(windowDays))
		horizonDays := int64(max(0, in.LeadTimeDays) + max(0, in.SafetyStockDays))
		ropRat := new(big.Rat).Mul(dailyRat, big.NewRat(horizonDays, 1))
		rop := ceilRat(ropRat)

		var eoqPtr *int
		if outflow > 0 && in.OrderingCostCents != nil && *in.OrderingCostCents > 0 &&
			in.HoldingCostAnnualCents != nil && *in.HoldingCostAnnualCents > 0 {
			// Annual demand D = dailyConsumption * 365; EOQ = ceil(sqrt(2 * D * S / H))
			// S and H are both in cents, so S/H is dimensionless.
			annualDemand := new(big.Rat).Mul(dailyRat, big.NewRat(365, 1))
			costRatio := big.NewRat(*in.OrderingCostCents, *in.HoldingCostAnnualCents)
			inside := new(big.Rat).Mul(big.NewRat(2, 1), new(big.Rat).Mul(annualDemand, costRatio))
			insideF, _ := inside.Float64()
			if insideF > 0 && !math.IsNaN(insideF) {
				var eoqVal int
				if math.IsInf(insideF, 1) {
					eoqVal = math.MaxInt32
				} else {
					eoqF := math.Ceil(math.Sqrt(insideF))
					if eoqF >= float64(math.MaxInt32) {
						eoqVal = math.MaxInt32
					} else if eoqF < 1 {
						eoqVal = 1
					} else {
						eoqVal = int(eoqF)
					}
				}
				eoqPtr = &eoqVal
			}
		}

		out = append(out, ReplenishmentRecommendation{
			ItemID:              in.ItemID,
			SKU:                 in.SKU,
			Name:                in.Name,
			Category:            in.Category,
			DailyConsumption:    FormatRat2(dailyRat),
			LeadTimeDays:        max(0, in.LeadTimeDays),
			SafetyStockDays:     max(0, in.SafetyStockDays),
			CurrentMinStock:     in.CurrentMinStock,
			RecommendedMinStock: rop,
			CurrentParLevel:     in.CurrentParLevel,
			CurrentQty:          in.CurrentQty,
			RecommendedOrderQty: eoqPtr,
		})
	}
	return out
}

// ParseBigCents parses a canonical decimal monetary string of arbitrary precision into exact minor units (cents).
func ParseBigCents(raw string) (*big.Int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("%w: empty monetary amount", ErrValidation)
	}
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	} else if s[0] == '+' {
		s = s[1:]
	}
	if s == "" {
		return nil, fmt.Errorf("%w: invalid monetary amount %q", ErrValidation, raw)
	}

	intPart := s
	fracPart := "00"
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		intPart = s[:dot]
		fracPart = s[dot+1:]
		if len(fracPart) == 0 || len(fracPart) > 2 {
			return nil, fmt.Errorf("%w: invalid decimal precision in %q", ErrValidation, raw)
		}
		if len(fracPart) == 1 {
			fracPart += "0"
		}
	}
	if intPart == "" {
		intPart = "0"
	}

	for i := 0; i < len(intPart); i++ {
		if intPart[i] < '0' || intPart[i] > '9' {
			return nil, fmt.Errorf("%w: invalid integer digit in %q", ErrValidation, raw)
		}
	}
	for i := 0; i < 2; i++ {
		if fracPart[i] < '0' || fracPart[i] > '9' {
			return nil, fmt.Errorf("%w: invalid fractional digit in %q", ErrValidation, raw)
		}
	}

	whole, ok := new(big.Int).SetString(intPart, 10)
	if !ok {
		return nil, fmt.Errorf("%w: invalid monetary integer %q", ErrValidation, raw)
	}
	total := new(big.Int).Mul(whole, big.NewInt(100))
	frac := int64(fracPart[0]-'0')*10 + int64(fracPart[1]-'0')
	total.Add(total, big.NewInt(frac))
	if neg {
		total.Neg(total)
	}
	return total, nil
}

// ParseCents parses a canonical PostgreSQL NUMERIC(12,2) / NUMERIC(18,2) string into exact minor units (cents).
func ParseCents(raw string) (int64, error) {
	b, err := ParseBigCents(raw)
	if err != nil {
		return 0, err
	}
	if !b.IsInt64() {
		return 0, fmt.Errorf("%w: monetary amount %q overflows int64", ErrValidation, raw)
	}
	return b.Int64(), nil
}

// FormatBigCents formats arbitrary-precision minor-unit cents as a 2-decimal string (e.g. 1250 -> "12.50").
func FormatBigCents(cents *big.Int) string {
	if cents == nil || cents.Sign() == 0 {
		return "0.00"
	}
	neg := cents.Sign() < 0
	abs := new(big.Int).Abs(cents)
	whole, frac := new(big.Int).QuoRem(abs, big.NewInt(100), new(big.Int))
	if neg && (whole.Sign() > 0 || frac.Sign() > 0) {
		return fmt.Sprintf("-%s.%02d", whole.String(), frac.Int64())
	}
	return fmt.Sprintf("%s.%02d", whole.String(), frac.Int64())
}

// FormatCents formats exact minor-unit cents as a 2-decimal string (e.g. 1250 -> "12.50").
func FormatCents(cents int64) string {
	return FormatBigCents(big.NewInt(cents))
}

func orZeroBig(v *big.Int) *big.Int {
	if v == nil {
		return new(big.Int)
	}
	return v
}

// FormatRat2 rounds r half-up to 2 decimal places using exact rational arithmetic.
func FormatRat2(r *big.Rat) string {
	if r == nil {
		return "0.00"
	}
	scaled := new(big.Rat).Mul(r, big.NewRat(100, 1))
	neg := scaled.Sign() < 0
	absScaled := new(big.Rat).Abs(scaled)
	num := new(big.Int).Set(absScaled.Num())
	den := absScaled.Denom()
	quo, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	// Half-up rounding: 2*rem >= den -> round up.
	twoRem := new(big.Int).Mul(rem, big.NewInt(2))
	if twoRem.Cmp(den) >= 0 {
		quo.Add(quo, big.NewInt(1))
	}
	hundred := big.NewInt(100)
	whole, frac := new(big.Int).QuoRem(quo, hundred, new(big.Int))
	if neg && (whole.Sign() > 0 || frac.Sign() > 0) {
		return fmt.Sprintf("-%s.%02d", whole.String(), frac.Int64())
	}
	return fmt.Sprintf("%s.%02d", whole.String(), frac.Int64())
}

func ceilRat(r *big.Rat) int {
	if r == nil || r.Sign() <= 0 {
		return 0
	}
	quo, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if rem.Sign() > 0 {
		quo.Add(quo, big.NewInt(1))
	}
	if !quo.IsInt64() {
		return math.MaxInt32
	}
	v := quo.Int64()
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(v)
}
