package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MaxEmailBytes       = 320
	MaxSubjectBytes     = 255
	MaxFullNameBytes    = 200
	MaxBearerTokenBytes = 4096
)

var (
	ErrInvalidToken = errors.New("invalid or expired token")
	ErrValidation   = errors.New("validation error")
)

// User represents a local JIT-provisioned human account in magatzem.users.
type User struct {
	ID              uuid.UUID
	AuthIssuer      *string
	ExternalSubject *string
	Email           string
	FullName        string
	Status          string
}

// OIDCClaims represents verified identity claims extracted from an Authentik OIDC token (or /userinfo).
type OIDCClaims struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	FullName      string
	ExpiresAt     *time.Time
}

// AuthPublicConfig describes the public Authentik OIDC parameters required by clients.
type AuthPublicConfig struct {
	Provider  string `json:"provider"`
	IssuerURL string `json:"issuerUrl"`
	Audience  string `json:"audience"`
	ClientID  string `json:"clientId"`
}

// WorkspaceSummary describes an active workspace membership exposed by GET /v1/auth/me.
type WorkspaceSummary struct {
	WorkspaceID     uuid.UUID `json:"workspaceId"`
	Name            string    `json:"name"`
	TimeZone        string    `json:"timeZone"`
	DefaultCurrency string    `json:"defaultCurrency"`
	Status          string    `json:"status"`
	Role            string    `json:"role"`
	InventoryRead   string    `json:"inventoryRead"`
	InventoryUse    string    `json:"inventoryUse"`
	InventoryManage string    `json:"inventoryManage"`
	AnalyticsRead   string    `json:"analyticsRead"`
}

// UserProfile describes the authenticated human caller and their active workspace memberships.
type UserProfile struct {
	UserID     uuid.UUID          `json:"userId"`
	Email      string             `json:"email"`
	FullName   string             `json:"fullName"`
	Status     string             `json:"status"`
	Workspaces []WorkspaceSummary `json:"workspaces"`
}

func sanitizeClaimString(s string) (string, error) {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("%w: claim contains invalid UTF-8 or NUL byte", ErrInvalidToken)
	}
	return strings.TrimSpace(s), nil
}

// truncateUTF8Bytes truncates a valid UTF-8 string to at most maxBytes without splitting multi-byte runes.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := 0
	for i, r := range s {
		w := utf8.RuneLen(r)
		if w < 0 || i+w > maxBytes {
			break
		}
		end = i + w
	}
	return strings.TrimSpace(s[:end])
}

// NormalizeVerifiedTokenClaims checks mandatory token identity claims (iss, sub) while leaving email optional
// for stock Authentik access tokens that omit profile claims outside /userinfo.
func NormalizeVerifiedTokenClaims(c OIDCClaims) (OIDCClaims, error) {
	issuer, err := sanitizeClaimString(c.Issuer)
	if err != nil {
		return OIDCClaims{}, err
	}
	if issuer == "" {
		return OIDCClaims{}, fmt.Errorf("%w: issuer is required", ErrInvalidToken)
	}

	sub, err := sanitizeClaimString(c.Subject)
	if err != nil {
		return OIDCClaims{}, err
	}
	if sub == "" || len(sub) > MaxSubjectBytes {
		return OIDCClaims{}, fmt.Errorf("%w: subject is missing or oversized", ErrInvalidToken)
	}

	email, err := sanitizeClaimString(c.Email)
	if err != nil {
		return OIDCClaims{}, err
	}
	email = strings.ToLower(email)
	if len(email) > MaxEmailBytes {
		return OIDCClaims{}, fmt.Errorf("%w: email claim exceeds maximum length", ErrInvalidToken)
	}

	fullName, err := sanitizeClaimString(c.FullName)
	if err != nil {
		return OIDCClaims{}, err
	}
	fullName = truncateUTF8Bytes(fullName, MaxFullNameBytes)

	return OIDCClaims{
		Issuer:        issuer,
		Subject:       sub,
		Email:         email,
		EmailVerified: c.EmailVerified,
		FullName:      fullName,
		ExpiresAt:     c.ExpiresAt,
	}, nil
}

// NormalizeProvisioningClaims enforces a non-empty email and UTF-8-safe display name fallback before JIT DB insert.
func NormalizeProvisioningClaims(c OIDCClaims) (OIDCClaims, error) {
	norm, err := NormalizeVerifiedTokenClaims(c)
	if err != nil {
		return OIDCClaims{}, err
	}
	if norm.Email == "" {
		return OIDCClaims{}, fmt.Errorf("%w: email claim is required for provisioning", ErrInvalidToken)
	}
	if norm.FullName == "" {
		norm.FullName = truncateUTF8Bytes(norm.Email, MaxFullNameBytes)
	}
	return norm, nil
}

// GenerateOpaqueToken generates a 256-bit random token with prefix and its lowercase SHA-256 hex digest.
func GenerateOpaqueToken(prefix string) (raw string, hashHex string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate random token: %w", err)
	}
	raw = prefix + base64.RawURLEncoding.EncodeToString(buf)
	return raw, SHA256Hex(raw), nil
}

// SHA256Hex returns the lowercase 64-character hex SHA-256 digest of raw.
func SHA256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
