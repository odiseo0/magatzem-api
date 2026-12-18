package domain

import (
	"slices"
	"time"

	"github.com/google/uuid"
)

// PrincipalKind distinguishes authenticated human users from external integration tokens.
type PrincipalKind string

const (
	PrincipalUser             PrincipalKind = "user"
	PrincipalIntegrationToken PrincipalKind = "integration_token"
)

// Principal holds the authenticated caller identity attached to the request context.
type Principal struct {
	Kind               PrincipalKind
	UserID             uuid.UUID
	IntegrationTokenID uuid.UUID
	WorkspaceID        uuid.UUID
	Scopes             []string
	TokenExpiresAt     *time.Time
}

// HasScope reports whether an integration token principal includes scope.
func (p Principal) HasScope(scope string) bool {
	if p.Kind != PrincipalIntegrationToken {
		return false
	}
	return slices.Contains(p.Scopes, scope)
}

// IntegrationTokenRecord represents a persisted integration token in magatzem.integration_tokens.
type IntegrationTokenRecord struct {
	ID          uuid.UUID
	WorkspaceID uuid.UUID
	TokenPrefix string
	TokenHash   string
	Scopes      []string
	Status      string
	ExpiresAt   *time.Time
	LastUsedAt  *time.Time
}
