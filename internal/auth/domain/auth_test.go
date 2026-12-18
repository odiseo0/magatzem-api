package domain_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/odiseo0/magatzem-api/internal/auth/domain"
)

func TestNormalizeVerifiedAndProvisioningClaims(t *testing.T) {
	// Token without email passes NormalizeVerifiedTokenClaims (stock Authentik access_token),
	// but fails NormalizeProvisioningClaims.
	verified, err := domain.NormalizeVerifiedTokenClaims(domain.OIDCClaims{
		Issuer:  " https://sso.example.com/application/o/magatzem/ ",
		Subject: " sub-123 ",
	})
	if err != nil {
		t.Fatalf("NormalizeVerifiedTokenClaims without email: %v", err)
	}
	if verified.Issuer != "https://sso.example.com/application/o/magatzem/" || verified.Subject != "sub-123" || verified.Email != "" {
		t.Fatalf("unexpected verified claims: %+v", verified)
	}
	if _, err := domain.NormalizeProvisioningClaims(verified); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken when provisioning without email, got %v", err)
	}

	// Provisioning with email falls back FullName -> Email and normalizes email case.
	prov, err := domain.NormalizeProvisioningClaims(domain.OIDCClaims{
		Issuer:        verified.Issuer,
		Subject:       verified.Subject,
		Email:         "  Operario@Magatzem.TEST ",
		EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("NormalizeProvisioningClaims: %v", err)
	}
	if prov.Email != "operario@magatzem.test" || prov.FullName != "operario@magatzem.test" {
		t.Fatalf("unexpected provisioning claims: %+v", prov)
	}

	// Multibyte UTF-8 truncation at boundary 200 never produces invalid UTF-8.
	longMulti := strings.Repeat("a", domain.MaxFullNameBytes-1) + "ñáéíóú"
	provMulti, err := domain.NormalizeProvisioningClaims(domain.OIDCClaims{
		Issuer:   verified.Issuer,
		Subject:  verified.Subject,
		Email:    "utf8@magatzem.test",
		FullName: longMulti,
	})
	if err != nil {
		t.Fatalf("NormalizeProvisioningClaims multibyte: %v", err)
	}
	if len(provMulti.FullName) > domain.MaxFullNameBytes || !utf8.ValidString(provMulti.FullName) {
		t.Fatalf("invalid UTF-8 or over-limit FullName (len=%d valid=%v)", len(provMulti.FullName), utf8.ValidString(provMulti.FullName))
	}
	if len(provMulti.FullName) != domain.MaxFullNameBytes-1 {
		t.Fatalf("expected truncation before crossing 2-byte 'ñ', got len=%d", len(provMulti.FullName))
	}

	// NUL byte and invalid UTF-8 are rejected cleanly.
	if _, err := domain.NormalizeVerifiedTokenClaims(domain.OIDCClaims{
		Issuer:   verified.Issuer,
		Subject:  verified.Subject,
		FullName: "Bad\x00Name",
	}); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for NUL byte, got %v", err)
	}
	if _, err := domain.NormalizeVerifiedTokenClaims(domain.OIDCClaims{
		Issuer:   verified.Issuer,
		Subject:  verified.Subject,
		FullName: string([]byte{0xff, 0xfe}),
	}); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for invalid UTF-8, got %v", err)
	}
}
