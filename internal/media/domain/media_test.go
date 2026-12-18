package domain

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestBuildObjectKeyAndValidation(t *testing.T) {
	wsID := uuid.Must(uuid.NewV7())
	mediaID := uuid.Must(uuid.NewV7())
	now := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)

	key, err := BuildObjectKey(wsID, mediaID, PurposeItemPhoto, "image/webp", now)
	if err != nil {
		t.Fatalf("BuildObjectKey: %v", err)
	}
	want := "workspaces/" + wsID.String() + "/item_photo/2026/12/" + mediaID.String() + ".webp"
	if key != want {
		t.Fatalf("key = %q, want %q", key, want)
	}

	docKey, err := BuildObjectKey(wsID, mediaID, PurposeDocument, "application/pdf; charset=binary", now)
	if err != nil {
		t.Fatalf("BuildObjectKey pdf: %v", err)
	}
	if !strings.HasSuffix(docKey, ".pdf") {
		t.Fatalf("expected .pdf extension, got %q", docKey)
	}

	// PDF is forbidden for photo purposes.
	if _, err := BuildObjectKey(wsID, mediaID, PurposeIncidentPhoto, "application/pdf", now); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for pdf on incident_photo, got %v", err)
	}
	// Unknown MIME / path traversal attempts rejected.
	if _, err := BuildObjectKey(wsID, mediaID, PurposeDocument, "image/svg+xml; name=../../evil.svg", now); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for svg, got %v", err)
	}
	// Invalid UUIDv4 rejected.
	if _, err := BuildObjectKey(wsID, uuid.New(), PurposeItemPhoto, "image/png", now); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for UUIDv4 mediaID, got %v", err)
	}
}

func TestValidateByteSizeAndSHA256(t *testing.T) {
	if err := ValidateByteSize(0); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for size 0, got %v", err)
	}
	if err := ValidateByteSize(MaxMediaByteSize + 1); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for oversized file, got %v", err)
	}
	if err := ValidateByteSize(1024); err != nil {
		t.Fatalf("unexpected error for valid size: %v", err)
	}

	upper := strings.Repeat("A", 64)
	norm, err := NormalizeOptionalSHA256(&upper)
	if err != nil {
		t.Fatalf("NormalizeOptionalSHA256 valid: %v", err)
	}
	if norm == nil || *norm != strings.Repeat("a", 64) {
		t.Fatalf("expected lowercase sha256, got %v", norm)
	}

	bad := "not-a-sha"
	if _, err := NormalizeOptionalSHA256(&bad); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid sha256, got %v", err)
	}
}
