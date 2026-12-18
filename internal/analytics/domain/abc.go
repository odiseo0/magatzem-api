package domain

import (
	"bytes"
	"fmt"
	"math/big"
	"slices"

	"github.com/google/uuid"
)

// ABCClass represents Pareto ABC inventory classification.
type ABCClass string

const (
	ABCClassA ABCClass = "A"
	ABCClassB ABCClass = "B"
	ABCClassC ABCClass = "C"
)

// Valid reports whether c is a valid ABC class.
func (c ABCClass) Valid() bool {
	return c == ABCClassA || c == ABCClassB || c == ABCClassC
}

// ABCSKUInput provides consumption value and current stock for one active SKU over an analysis window.
type ABCSKUInput struct {
	ItemID                uuid.UUID
	SKU                   *string
	Name                  string
	Category              string
	TotalOutflowQty       int64
	ConsumptionValueCents *big.Int
	CurrentQty            int64
	MinStock              int
}

// ABCSKUEntry is a single classified SKU row returned by GET /v1/analytics/abc.
type ABCSKUEntry struct {
	ItemID               uuid.UUID `json:"itemId"`
	SKU                  *string   `json:"sku,omitempty"`
	Name                 string    `json:"name"`
	Category             string    `json:"category"`
	Class                ABCClass  `json:"class"`
	TotalOutflowQty      int64     `json:"totalOutflowQty"`
	ConsumptionValue     string    `json:"consumptionValue"`
	ValueSharePct        string    `json:"valueSharePct"`
	CumulativeSharePct   string    `json:"cumulativeSharePct"`
	CurrentQty           int64     `json:"currentQty"`
	MinStock             int       `json:"minStock"`
	IsStockoutOrLowStock bool      `json:"isStockoutOrLowStock"`
}

// ABCClassificationResult carries the ranked Pareto 80/15/5 output.
type ABCClassificationResult struct {
	WindowDays            int           `json:"windowDays"`
	Currency              string        `json:"currency"`
	TotalConsumptionValue string        `json:"totalConsumptionValue"`
	TotalSKUs             int           `json:"totalSkus"`
	ClassACount           int           `json:"classACount"`
	ClassBCount           int           `json:"classBCount"`
	ClassCCount           int           `json:"classCCount"`
	Items                 []ABCSKUEntry `json:"items"`
}

// ClassifyABC ranks inputs descending by consumption value and assigns cumulative 80/15/5 classes
// using exact rational arithmetic (no float64 for monetary values).
func ClassifyABC(windowDays int, currency string, inputs []ABCSKUInput) (ABCClassificationResult, error) {
	if windowDays != 90 && windowDays != 180 {
		return ABCClassificationResult{}, fmt.Errorf("%w: windowDays must be 90 or 180", ErrValidation)
	}

	sorted := make([]ABCSKUInput, len(inputs))
	copy(sorted, inputs)
	slices.SortFunc(sorted, func(a, b ABCSKUInput) int {
		if cmp := orZeroBig(a.ConsumptionValueCents).Cmp(orZeroBig(b.ConsumptionValueCents)); cmp != 0 {
			return -cmp
		}
		if a.TotalOutflowQty != b.TotalOutflowQty {
			if a.TotalOutflowQty > b.TotalOutflowQty {
				return -1
			}
			return 1
		}
		return bytes.Compare(a.ItemID[:], b.ItemID[:])
	})

	totalCents := new(big.Int)
	for _, in := range sorted {
		v := orZeroBig(in.ConsumptionValueCents)
		if v.Sign() > 0 {
			totalCents.Add(totalCents, v)
		}
	}

	entries := make([]ABCSKUEntry, 0, len(sorted))
	res := ABCClassificationResult{
		WindowDays:            windowDays,
		Currency:              currency,
		TotalConsumptionValue: FormatBigCents(totalCents),
		TotalSKUs:             len(sorted),
		Items:                 entries,
	}

	cumCents := new(big.Int)
	eighty := big.NewRat(80, 1)
	ninetyFive := big.NewRat(95, 1)
	hundred := big.NewRat(100, 1)
	for i, in := range sorted {
		val := new(big.Int).Set(orZeroBig(in.ConsumptionValueCents))
		if val.Sign() < 0 {
			val.SetInt64(0)
		}
		cumCents.Add(cumCents, val)

		sharePct := "0.00"
		cumPct := "0.00"
		class := ABCClassC

		if totalCents.Sign() > 0 {
			shareRat := new(big.Rat).Mul(new(big.Rat).SetFrac(val, totalCents), hundred)
			cumRat := new(big.Rat).Mul(new(big.Rat).SetFrac(cumCents, totalCents), hundred)
			sharePct = FormatRat2(shareRat)
			cumPct = FormatRat2(cumRat)

			if val.Sign() > 0 {
				// Pareto 80/15/5 cutoffs: <= 80% -> A, <= 95% -> B, > 95% -> C.
				// The top positive SKU is always A even if it exceeds 80% on its own.
				if i == 0 || cumRat.Cmp(eighty) <= 0 {
					class = ABCClassA
				} else if cumRat.Cmp(ninetyFive) <= 0 {
					class = ABCClassB
				} else {
					class = ABCClassC
				}
			}
		}

		switch class {
		case ABCClassA:
			res.ClassACount++
		case ABCClassB:
			res.ClassBCount++
		default:
			res.ClassCCount++
		}

		entries = append(entries, ABCSKUEntry{
			ItemID:               in.ItemID,
			SKU:                  in.SKU,
			Name:                 in.Name,
			Category:             in.Category,
			Class:                class,
			TotalOutflowQty:      in.TotalOutflowQty,
			ConsumptionValue:     FormatBigCents(val),
			ValueSharePct:        sharePct,
			CumulativeSharePct:   cumPct,
			CurrentQty:           in.CurrentQty,
			MinStock:             in.MinStock,
			IsStockoutOrLowStock: in.CurrentQty <= int64(in.MinStock),
		})
	}
	res.Items = entries
	return res, nil
}
