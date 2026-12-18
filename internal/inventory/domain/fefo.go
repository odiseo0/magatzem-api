package domain

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"time"
	// Embed IANA timezone database so workspace local civil dates work identically on Windows without system tzdata.
	// Source: https://pkg.go.dev/time/tzdata
	_ "time/tzdata"

	"github.com/google/uuid"
)

// ExpiryBand classifies batch expiration urgency relative to the workspace local civil date.
type ExpiryBand string

const (
	ExpiryBandExpired     ExpiryBand = "expired"
	ExpiryBandExpiring30d ExpiryBand = "expiring_30d"
	ExpiryBandExpiring60d ExpiryBand = "expiring_60d"
	ExpiryBandExpiring90d ExpiryBand = "expiring_90d"
	ExpiryBandValid       ExpiryBand = "valid"
)

func (b ExpiryBand) Valid() bool {
	switch b {
	case ExpiryBandExpired, ExpiryBandExpiring30d, ExpiryBandExpiring60d, ExpiryBandExpiring90d, ExpiryBandValid:
		return true
	default:
		return false
	}
}

// DateOnlyUTC normalizes a timestamp to civil midnight UTC (YYYY-MM-DD 00:00:00 UTC).
func DateOnlyUTC(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// LocalToday computes the current civil date in timeZone (normalized to UTC midnight for date comparisons).
func LocalToday(now time.Time, timeZone string) (time.Time, error) {
	tz, err := SanitizeText(timeZone)
	if err != nil {
		return time.Time{}, err
	}
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: invalid workspace timeZone %q", ErrValidation, tz)
	}
	local := now.In(loc)
	return DateOnlyUTC(local), nil
}

// ClassifyExpiryBand categorizes expiresAt relative to localToday:
// < 0d => expired, 0..30d => expiring_30d, 31..60d => expiring_60d, 61..90d => expiring_90d, > 90d => valid.
func ClassifyExpiryBand(expiresAt, localToday time.Time) ExpiryBand {
	exp := DateOnlyUTC(expiresAt)
	today := DateOnlyUTC(localToday)
	days := (exp.Unix() - today.Unix()) / 86400
	switch {
	case days < 0:
		return ExpiryBandExpired
	case days <= 30:
		return ExpiryBandExpiring30d
	case days <= 60:
		return ExpiryBandExpiring60d
	case days <= 90:
		return ExpiryBandExpiring90d
	default:
		return ExpiryBandValid
	}
}

// FEFOBatch represents a candidate batch input for deterministic FEFO allocation.
type FEFOBatch struct {
	ID           uuid.UUID
	ExpiresAt    time.Time
	QtyRemaining int
	Status       BatchStatus
}

// FEFOAllocation represents a single batch consumption step selected by AllocateFEFO.
type FEFOAllocation struct {
	BatchID   uuid.UUID
	Qty       int
	QtyBefore int
	QtyAfter  int
}

// AllocateFEFO deterministically allocates requestedQty across active, non-expired batches
// ordered strictly by (expires_at ASC, id ASC). It never mutates the input slice.
func AllocateFEFO(batches []FEFOBatch, requestedQty int, localToday time.Time) ([]FEFOAllocation, error) {
	if requestedQty <= 0 {
		return nil, fmt.Errorf("%w: requestedQty must be > 0", ErrValidation)
	}
	if localToday.IsZero() {
		return nil, fmt.Errorf("%w: localToday is required", ErrValidation)
	}
	today := DateOnlyUTC(localToday)

	eligible := make([]FEFOBatch, 0, len(batches))
	totalAvailable := 0
	for _, b := range batches {
		if b.Status != BatchStatusActive || b.QtyRemaining <= 0 {
			continue
		}
		exp := DateOnlyUTC(b.ExpiresAt)
		if exp.Before(today) {
			continue
		}
		eligible = append(eligible, FEFOBatch{
			ID:           b.ID,
			ExpiresAt:    exp,
			QtyRemaining: b.QtyRemaining,
			Status:       b.Status,
		})
		totalAvailable += b.QtyRemaining
	}

	if totalAvailable < requestedQty {
		return nil, &InsufficientStockError{
			AvailableQty:   totalAvailable,
			RequestedDelta: -requestedQty,
		}
	}

	slices.SortFunc(eligible, func(a, b FEFOBatch) int {
		if c := cmp.Compare(a.ExpiresAt.Unix(), b.ExpiresAt.Unix()); c != 0 {
			return c
		}
		return bytes.Compare(a.ID[:], b.ID[:])
	})

	remaining := requestedQty
	allocations := make([]FEFOAllocation, 0, len(eligible))
	for _, b := range eligible {
		if remaining == 0 {
			break
		}
		take := min(remaining, b.QtyRemaining)
		allocations = append(allocations, FEFOAllocation{
			BatchID:   b.ID,
			Qty:       take,
			QtyBefore: b.QtyRemaining,
			QtyAfter:  b.QtyRemaining - take,
		})
		remaining -= take
	}
	return allocations, nil
}

// ValidateExplicitBatchForOutflow checks whether an explicitly chosen batch can fulfill requestedQty on localToday.
func ValidateExplicitBatchForOutflow(b FEFOBatch, requestedQty int, localToday time.Time) error {
	if requestedQty <= 0 {
		return fmt.Errorf("%w: requestedQty must be > 0", ErrValidation)
	}
	if localToday.IsZero() {
		return fmt.Errorf("%w: localToday is required", ErrValidation)
	}
	if b.Status == BatchStatusQuarantined {
		return ErrQuarantinedBatchBlocked
	}
	if DateOnlyUTC(b.ExpiresAt).Before(DateOnlyUTC(localToday)) {
		return ErrExpiredBatchBlocked
	}
	if b.Status != BatchStatusActive || b.QtyRemaining < requestedQty {
		avail := b.QtyRemaining
		if b.Status != BatchStatusActive || avail < 0 {
			avail = 0
		}
		return &InsufficientStockError{
			AvailableQty:   avail,
			RequestedDelta: -requestedQty,
		}
	}
	return nil
}
