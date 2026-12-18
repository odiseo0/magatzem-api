package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	PermInventoryRead   = "inventory_read"
	PermInventoryUse    = "inventory_use"
	PermInventoryManage = "inventory_manage"
	PermAnalyticsRead   = "analytics_read"

	ScopeRFIDIngest      = "rfid:ingest"
	ScopeInventoryRead   = "inventory:read"
	ScopeInventoryUse    = "inventory:use"
	ScopeInventoryManage = "inventory:manage"

	PermissionNone    = "none"
	PermissionGranted = "granted"

	MaxTokenNameBytes = 120
	MaxTokenScopes    = 16
)

var (
	ErrValidation      = errors.New("validation error")
	ErrForbidden       = errors.New("forbidden permission")
	ErrNotFound        = errors.New("not found")
	ErrVersionConflict = errors.New("version conflict")
)

var allowedScopes = []string{
	ScopeRFIDIngest,
	ScopeInventoryRead,
	ScopeInventoryUse,
	ScopeInventoryManage,
}

// IsValidUUIDv7 reports whether id is a valid RFC 9562 UUID version 7.
func IsValidUUIDv7(id uuid.UUID) bool {
	return id != uuid.Nil && id.Version() == 7 && id.Variant() == uuid.RFC4122
}

// Permissions holds the four independent workspace member permissions.
type Permissions struct {
	InventoryRead   string `json:"inventoryRead"`
	InventoryUse    string `json:"inventoryUse"`
	InventoryManage string `json:"inventoryManage"`
	AnalyticsRead   string `json:"analyticsRead"`
}

// Validate checks that every permission field is either "none" or "granted" in deterministic order.
func (p Permissions) Validate() error {
	fields := []struct {
		name string
		val  string
	}{
		{name: "inventoryRead", val: p.InventoryRead},
		{name: "inventoryUse", val: p.InventoryUse},
		{name: "inventoryManage", val: p.InventoryManage},
		{name: "analyticsRead", val: p.AnalyticsRead},
	}
	for _, f := range fields {
		if f.val != PermissionNone && f.val != PermissionGranted {
			return fmt.Errorf("%w: %s must be 'none' or 'granted'", ErrValidation, f.name)
		}
	}
	return nil
}

// IsReducedBy reports whether any permission changes from granted in p to none in next.
func (p Permissions) IsReducedBy(next Permissions) bool {
	return (p.InventoryRead == PermissionGranted && next.InventoryRead == PermissionNone) ||
		(p.InventoryUse == PermissionGranted && next.InventoryUse == PermissionNone) ||
		(p.InventoryManage == PermissionGranted && next.InventoryManage == PermissionNone) ||
		(p.AnalyticsRead == PermissionGranted && next.AnalyticsRead == PermissionNone)
}

// AllGranted reports whether all four permissions are granted (required for owner role).
func (p Permissions) AllGranted() bool {
	return p.InventoryRead == PermissionGranted &&
		p.InventoryUse == PermissionGranted &&
		p.InventoryManage == PermissionGranted &&
		p.AnalyticsRead == PermissionGranted
}

// Has reports whether the named permission is granted.
func (p Permissions) Has(perm string) bool {
	switch perm {
	case PermInventoryRead:
		return p.InventoryRead == PermissionGranted
	case PermInventoryUse:
		return p.InventoryUse == PermissionGranted
	case PermInventoryManage:
		return p.InventoryManage == PermissionGranted
	case PermAnalyticsRead:
		return p.AnalyticsRead == PermissionGranted
	default:
		return false
	}
}

// WorkspaceContext describes the active workspace and caller RBAC state.
type WorkspaceContext struct {
	WorkspaceID     uuid.UUID   `json:"workspaceId"`
	Name            string      `json:"name"`
	TimeZone        string      `json:"timeZone"`
	DefaultCurrency string      `json:"defaultCurrency"`
	Status          string      `json:"status"`
	Role            string      `json:"role"`
	Permissions     Permissions `json:"permissions"`
}

// HasPermission reports whether the caller holds perm inside this workspace context.
func (c WorkspaceContext) HasPermission(perm string) bool {
	if c.Role == "owner" {
		return true
	}
	return c.Permissions.Has(perm)
}

// Member represents a workspace member joined with its user profile.
type Member struct {
	ID          uuid.UUID   `json:"id"`
	WorkspaceID uuid.UUID   `json:"workspaceId"`
	UserID      uuid.UUID   `json:"userId"`
	Email       string      `json:"email"`
	FullName    string      `json:"fullName"`
	UserStatus  string      `json:"userStatus"`
	Role        string      `json:"role"`
	Permissions Permissions `json:"permissions"`
	Status      string      `json:"status"`
	Version     int         `json:"version"`
	CreatedAt   time.Time   `json:"createdAt"`
	UpdatedAt   time.Time   `json:"updatedAt"`
}

// IntegrationTokenView is the safe public projection of an integration token (no hash or secret).
type IntegrationTokenView struct {
	ID              uuid.UUID  `json:"id"`
	WorkspaceID     uuid.UUID  `json:"workspaceId"`
	Name            string     `json:"name"`
	TokenPrefix     string     `json:"tokenPrefix"`
	Scopes          []string   `json:"scopes"`
	Status          string     `json:"status"`
	ExpiresAt       *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt      *time.Time `json:"lastUsedAt,omitempty"`
	CreatedByUserID uuid.UUID  `json:"createdByUserId"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

// CreatedIntegrationToken includes the one-time plaintext token returned on creation.
type CreatedIntegrationToken struct {
	IntegrationTokenView
	Token string `json:"token"`
}

// AccessRequirement specifies the RBAC requirement for an endpoint or use case.
// When AnyOf is non-empty, satisfying at least one sub-requirement grants access.
type AccessRequirement struct {
	OwnerOnly        bool
	HumanPermission  string
	IntegrationScope string
	AnyOf            []AccessRequirement
}

// ValidateTokenNameAndScopes trims name, validates scope values, and deduplicates scopes in order.
func ValidateTokenNameAndScopes(name string, scopes []string) (string, []string, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" || len(cleanName) > MaxTokenNameBytes {
		return "", nil, fmt.Errorf("%w: name must be between 1 and %d bytes", ErrValidation, MaxTokenNameBytes)
	}
	if len(scopes) == 0 {
		return "", nil, fmt.Errorf("%w: at least one scope is required", ErrValidation)
	}
	if len(scopes) > MaxTokenScopes {
		return "", nil, fmt.Errorf("%w: scopes cannot exceed %d entries", ErrValidation, MaxTokenScopes)
	}
	deduped := make([]string, 0, len(allowedScopes))
	for _, s := range scopes {
		trimmed := strings.TrimSpace(s)
		if !slices.Contains(allowedScopes, trimmed) {
			return "", nil, fmt.Errorf("%w: unsupported scope %q", ErrValidation, trimmed)
		}
		if !slices.Contains(deduped, trimmed) {
			deduped = append(deduped, trimmed)
		}
	}
	return cleanName, deduped, nil
}
