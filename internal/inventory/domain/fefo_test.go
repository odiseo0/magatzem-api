package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
)

func TestClassifyExpiryBandAndLocalToday(t *testing.T) {
	today := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		offsetDay int
		want      domain.ExpiryBand
	}{
		{name: "-1d", offsetDay: -1, want: domain.ExpiryBandExpired},
		{name: "0d", offsetDay: 0, want: domain.ExpiryBandExpiring30d},
		{name: "30d", offsetDay: 30, want: domain.ExpiryBandExpiring30d},
		{name: "31d", offsetDay: 31, want: domain.ExpiryBandExpiring60d},
		{name: "60d", offsetDay: 60, want: domain.ExpiryBandExpiring60d},
		{name: "61d", offsetDay: 61, want: domain.ExpiryBandExpiring90d},
		{name: "90d", offsetDay: 90, want: domain.ExpiryBandExpiring90d},
		{name: "91d", offsetDay: 91, want: domain.ExpiryBandValid},
		{name: "far-future", offsetDay: 365 * 500, want: domain.ExpiryBandValid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exp := today.AddDate(0, 0, tc.offsetDay)
			if got := domain.ClassifyExpiryBand(exp, today); got != tc.want {
				t.Fatalf("ClassifyExpiryBand(%s): got %q, want %q", exp.Format(time.DateOnly), got, tc.want)
			}
		})
	}

	// 2026-12-18 02:30 UTC is 2026-12-17 22:30 in America/Caracas (-04:00).
	instant := time.Date(2026, 12, 18, 2, 30, 0, 0, time.UTC)
	caracasToday, err := domain.LocalToday(instant, "America/Caracas")
	if err != nil {
		t.Fatalf("LocalToday(America/Caracas): %v", err)
	}
	if want := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC); !caracasToday.Equal(want) {
		t.Fatalf("America/Caracas localToday = %v, want %v", caracasToday, want)
	}
	utcToday, err := domain.LocalToday(instant, "")
	if err != nil {
		t.Fatalf("LocalToday(empty->UTC): %v", err)
	}
	if want := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC); !utcToday.Equal(want) {
		t.Fatalf("UTC localToday = %v, want %v", utcToday, want)
	}
	if _, err := domain.LocalToday(instant, "Invalid/Zone_Test"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid timezone, got %v", err)
	}
}

func TestAllocateFEFO(t *testing.T) {
	today := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	idExpired := uuid.MustParse("019b2a10-0000-7000-8000-000000000001")
	idQuar := uuid.MustParse("019b2a10-0000-7000-8000-000000000002")
	idDepl := uuid.MustParse("019b2a10-0000-7000-8000-000000000003")
	idToday := uuid.MustParse("019b2a10-0000-7000-8000-000000000004")
	idTieB := uuid.MustParse("019b2a10-0000-7000-8000-000000000020")
	idTieA := uuid.MustParse("019b2a10-0000-7000-8000-000000000010")
	idLater := uuid.MustParse("019b2a10-0000-7000-8000-000000000030")

	batches := []domain.FEFOBatch{
		{ID: idLater, ExpiresAt: today.AddDate(0, 0, 30), QtyRemaining: 5, Status: domain.BatchStatusActive},
		{ID: idExpired, ExpiresAt: today.AddDate(0, 0, -1), QtyRemaining: 10, Status: domain.BatchStatusActive},
		{ID: idQuar, ExpiresAt: today, QtyRemaining: 10, Status: domain.BatchStatusQuarantined},
		{ID: idDepl, ExpiresAt: today, QtyRemaining: 0, Status: domain.BatchStatusDepleted},
		{ID: idTieB, ExpiresAt: today.AddDate(0, 0, 5), QtyRemaining: 3, Status: domain.BatchStatusActive},
		{ID: idTieA, ExpiresAt: today.AddDate(0, 0, 5), QtyRemaining: 2, Status: domain.BatchStatusActive},
		{ID: idToday, ExpiresAt: today, QtyRemaining: 2, Status: domain.BatchStatusActive},
	}

	origFirst := batches[0].ID
	allocs, err := domain.AllocateFEFO(batches, 6, today)
	if err != nil {
		t.Fatalf("AllocateFEFO(6): %v", err)
	}
	if batches[0].ID != origFirst {
		t.Fatal("AllocateFEFO mutated input slice order")
	}

	want := []domain.FEFOAllocation{
		{BatchID: idToday, Qty: 2, QtyBefore: 2, QtyAfter: 0},
		{BatchID: idTieA, Qty: 2, QtyBefore: 2, QtyAfter: 0},
		{BatchID: idTieB, Qty: 2, QtyBefore: 3, QtyAfter: 1},
	}
	if len(allocs) != len(want) {
		t.Fatalf("allocations len = %d, want %d (%+v)", len(allocs), len(want), allocs)
	}
	for i := range want {
		if allocs[i] != want[i] {
			t.Fatalf("allocation[%d] = %+v, want %+v", i, allocs[i], want[i])
		}
	}

	// Requesting more than total eligible (2 + 2 + 3 + 5 = 12) returns ErrInsufficientStock with details.
	_, err = domain.AllocateFEFO(batches, 13, today)
	if !errors.Is(err, domain.ErrInsufficientStock) {
		t.Fatalf("expected ErrInsufficientStock, got %v", err)
	}
	var stockErr *domain.InsufficientStockError
	if !errors.As(err, &stockErr) || stockErr.AvailableQty != 12 || stockErr.RequestedDelta != -13 {
		t.Fatalf("unexpected InsufficientStockError: %+v", stockErr)
	}
}

func TestValidateExplicitBatchForOutflow(t *testing.T) {
	today := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	id := uuid.MustParse("019b2a10-0000-7000-8000-000000000001")

	if err := domain.ValidateExplicitBatchForOutflow(domain.FEFOBatch{
		ID: id, ExpiresAt: today.AddDate(0, 0, 10), QtyRemaining: 5, Status: domain.BatchStatusQuarantined,
	}, 1, today); !errors.Is(err, domain.ErrQuarantinedBatchBlocked) {
		t.Fatalf("quarantined: got %v, want ErrQuarantinedBatchBlocked", err)
	}

	if err := domain.ValidateExplicitBatchForOutflow(domain.FEFOBatch{
		ID: id, ExpiresAt: today.AddDate(0, 0, -1), QtyRemaining: 5, Status: domain.BatchStatusActive,
	}, 1, today); !errors.Is(err, domain.ErrExpiredBatchBlocked) {
		t.Fatalf("expired: got %v, want ErrExpiredBatchBlocked", err)
	}

	err := domain.ValidateExplicitBatchForOutflow(domain.FEFOBatch{
		ID: id, ExpiresAt: today, QtyRemaining: 2, Status: domain.BatchStatusActive,
	}, 3, today)
	if !errors.Is(err, domain.ErrInsufficientStock) {
		t.Fatalf("insufficient: got %v, want ErrInsufficientStock", err)
	}

	if err := domain.ValidateExplicitBatchForOutflow(domain.FEFOBatch{
		ID: id, ExpiresAt: today, QtyRemaining: 3, Status: domain.BatchStatusActive,
	}, 3, today); err != nil {
		t.Fatalf("valid explicit batch: got %v, want nil", err)
	}
}
