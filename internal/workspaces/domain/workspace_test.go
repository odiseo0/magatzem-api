package domain_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

func TestPermissionsValidateIsDeterministicAndChecksAllFields(t *testing.T) {
	invalid := domain.Permissions{
		InventoryRead:   "bad",
		InventoryUse:    "also_bad",
		InventoryManage: domain.PermissionGranted,
		AnalyticsRead:   "invalid",
	}

	first := invalid.Validate()
	if !errors.Is(first, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation, got %v", first)
	}
	if !strings.Contains(first.Error(), "inventoryRead") {
		t.Fatalf("expected first failing field inventoryRead, got %q", first.Error())
	}
	for i := 0; i < 20; i++ {
		if got := invalid.Validate(); got.Error() != first.Error() {
			t.Fatalf("non-deterministic Validate error: %q vs %q", got.Error(), first.Error())
		}
	}

	valid := domain.Permissions{
		InventoryRead:   domain.PermissionGranted,
		InventoryUse:    domain.PermissionNone,
		InventoryManage: domain.PermissionNone,
		AnalyticsRead:   domain.PermissionGranted,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid permissions, got %v", err)
	}
}

func TestPermissionsIsReducedBy(t *testing.T) {
	base := domain.Permissions{
		InventoryRead:   domain.PermissionGranted,
		InventoryUse:    domain.PermissionGranted,
		InventoryManage: domain.PermissionNone,
		AnalyticsRead:   domain.PermissionNone,
	}

	// Granting more permissions is not a reduction.
	upgraded := base
	upgraded.InventoryManage = domain.PermissionGranted
	if base.IsReducedBy(upgraded) {
		t.Fatal("expected upgrade not to count as reduction")
	}

	// Equal permissions are not a reduction.
	if base.IsReducedBy(base) {
		t.Fatal("expected unchanged permissions not to count as reduction")
	}

	// Revoking any granted permission is a reduction.
	downgraded := base
	downgraded.InventoryUse = domain.PermissionNone
	if !base.IsReducedBy(downgraded) {
		t.Fatal("expected revoking inventoryUse to count as reduction")
	}
}

func TestValidateTokenNameAndScopes(t *testing.T) {
	name, scopes, err := domain.ValidateTokenNameAndScopes("  Lector Muelle 1  ", []string{
		" rfid:ingest ",
		"inventory:read",
		"rfid:ingest",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "Lector Muelle 1" {
		t.Fatalf("name = %q, want trimmed", name)
	}
	if len(scopes) != 2 || scopes[0] != domain.ScopeRFIDIngest || scopes[1] != domain.ScopeInventoryRead {
		t.Fatalf("unexpected scopes: %v", scopes)
	}

	if _, _, err := domain.ValidateTokenNameAndScopes("Valid", []string{"admin:all"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("unsupported scope: got %v, want ErrValidation", err)
	}

	tooMany := make([]string, domain.MaxTokenScopes+1)
	for i := range tooMany {
		tooMany[i] = domain.ScopeRFIDIngest
	}
	if _, _, err := domain.ValidateTokenNameAndScopes("Valid", tooMany); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("excessive scopes slice: got %v, want ErrValidation", err)
	}
}
