package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	return uuid.Must(uuid.NewV7())
}

func TestValidateTagTargetsAndNormalization(t *testing.T) {
	wsID := mustV7(t)
	itemID := mustV7(t)
	uomID := mustV7(t)
	batchID := mustV7(t)
	locID := mustV7(t)

	// Valid item_unit tag normalizes EPC/TID to trimmed uppercase.
	rawTID := "  e280tid001 "
	tag := RFIDTag{
		ID:          mustV7(t),
		WorkspaceID: wsID,
		EPC:         "  e28011700000020a12345678 ",
		TID:         &rawTID,
		TagType:     TagTypeUHF,
		TargetType:  TargetItemUnit,
		ItemID:      &itemID,
		Status:      TagStatusActive,
	}
	if err := ValidateTag(&tag); err != nil {
		t.Fatalf("ValidateTag item_unit: %v", err)
	}
	if tag.EPC != "E28011700000020A12345678" || *tag.TID != "E280TID001" {
		t.Fatalf("expected normalized uppercase EPC/TID, got %q / %q", tag.EPC, *tag.TID)
	}

	// Valid item_uom_pack, batch, location.
	for name, tc := range map[string]RFIDTag{
		"item_uom_pack": {
			ID: mustV7(t), WorkspaceID: wsID, EPC: "EPC2", TagType: TagTypeUHF, TargetType: TargetItemUOMPack,
			ItemID: &itemID, ItemUOMID: &uomID, Status: TagStatusActive,
		},
		"batch": {
			ID: mustV7(t), WorkspaceID: wsID, EPC: "EPC3", TagType: TagTypeUHF, TargetType: TargetBatch,
			ItemID: &itemID, BatchID: &batchID, Status: TagStatusActive,
		},
		"location": {
			ID: mustV7(t), WorkspaceID: wsID, EPC: "EPC4", TagType: TagTypeNFC, TargetType: TargetLocation,
			LocationID: &locID, Status: TagStatusActive,
		},
	} {
		if err := ValidateTag(&tc); err != nil {
			t.Fatalf("%s ValidateTag: %v", name, err)
		}
	}

	// Invalid ck_mag_rfid_target combinations must fail pure domain validation before DB.
	badCases := []RFIDTag{
		{ID: mustV7(t), WorkspaceID: wsID, EPC: "B1", TagType: TagTypeUHF, TargetType: TargetItemUnit, Status: TagStatusActive},
		{ID: mustV7(t), WorkspaceID: wsID, EPC: "B2", TagType: TagTypeUHF, TargetType: TargetItemUOMPack, ItemID: &itemID, Status: TagStatusActive},
		{ID: mustV7(t), WorkspaceID: wsID, EPC: "B3", TagType: TagTypeUHF, TargetType: TargetBatch, ItemID: &itemID, ItemUOMID: &uomID, BatchID: &batchID, Status: TagStatusActive},
		{ID: mustV7(t), WorkspaceID: wsID, EPC: "B4", TagType: TagTypeNFC, TargetType: TargetLocation, LocationID: &locID, ItemID: &itemID, Status: TagStatusActive},
	}
	for i := range badCases {
		if err := ValidateTag(&badCases[i]); !errors.Is(err, ErrValidation) {
			t.Fatalf("badCase[%d] expected ErrValidation, got %v", i, err)
		}
	}
}

func TestDeduplicateReads(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Second)
	t2 := t0.Add(2 * time.Second)
	r1, r2 := int16(-52), int16(-44)

	deduped, err := DeduplicateReads([]ScanReadInput{
		{EPC: " e280abc ", RSSI: &r1, SeenAt: &t1},
		{EPC: "E280ABC", RSSI: &r2, SeenAt: &t2},
		{EPC: "E280XYZ", SeenAt: &t0},
	}, t0)
	if err != nil {
		t.Fatalf("DeduplicateReads: %v", err)
	}
	if len(deduped) != 2 {
		t.Fatalf("len(deduped)=%d, want 2", len(deduped))
	}
	if deduped[0].EPC != "E280ABC" || deduped[0].ReadCount != 2 || *deduped[0].RSSI != -44 ||
		!deduped[0].FirstSeenAt.Equal(t1) || !deduped[0].LastSeenAt.Equal(t2) {
		t.Fatalf("unexpected deduped[0]: %+v", deduped[0])
	}

	// Out-of-bounds RSSI (< -150 or > 50) must return ErrValidation; boundaries [-150, 50] are valid.
	minRSSI, maxRSSI := int16(-150), int16(50)
	if _, err := DeduplicateReads([]ScanReadInput{
		{EPC: "E280MIN", RSSI: &minRSSI},
		{EPC: "E280MAX", RSSI: &maxRSSI},
	}, t0); err != nil {
		t.Fatalf("boundary RSSI [-150, 50] failed: %v", err)
	}
	tooLow, tooHigh := int16(-151), int16(51)
	if _, err := DeduplicateReads([]ScanReadInput{{EPC: "E280LOW", RSSI: &tooLow}}, t0); !errors.Is(err, ErrValidation) {
		t.Fatalf("RSSI=-151 expected ErrValidation, got %v", err)
	}
	if _, err := DeduplicateReads([]ScanReadInput{{EPC: "E280HIGH", RSSI: &tooHigh}}, t0); !errors.Is(err, ErrValidation) {
		t.Fatalf("RSSI=51 expected ErrValidation, got %v", err)
	}
}
