package oidc

import (
	"context"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/odiseo0/magatzem-api/internal/auth/domain"
)

const (
	maxOIDCResponseBytes      = 1 << 20 // 1 MiB
	defaultJWKSCacheTTL       = 15 * time.Minute
	defaultHTTPTimeout        = 5 * time.Second
	defaultMinRefreshInterval = 30 * time.Second
	minRSAModulusBits         = 2048
)

// Config configures the Authentik OIDC JWT & JWKS verifier.
type Config struct {
	IssuerURL          string
	Audience           string
	JWKSURL            string
	UserInfoURL        string
	CacheTTL           time.Duration
	ClockSkew          time.Duration
	HTTPTimeout        time.Duration
	MinRefreshInterval time.Duration
	HTTPClient         *http.Client
	Now                func() time.Time
}

// Verifier cryptographically validates Authentik OIDC JWTs via Discovery/JWKS and resolves /userinfo on JIT.
type Verifier struct {
	issuerURL             string
	audience              string
	configuredJWKSURL     string
	configuredUserInfoURL string
	cacheTTL              time.Duration
	clockSkew             time.Duration
	httpTimeout           time.Duration
	minRefreshInterval    time.Duration
	httpClient            *http.Client
	now                   func() time.Time

	refreshMu   sync.Mutex // Serializes network discovery/JWKS refreshes without blocking cached readers.
	mu          sync.RWMutex
	jwksURL     string
	userInfoURL string
	keys        []jwkKey
	expiresAt   time.Time
	lastAttempt time.Time
	lastErr     error
}

type jwkKey struct {
	kid string
	alg string
	kty string
	pub any
}

// NewVerifier constructs a Verifier from cfg.
func NewVerifier(cfg Config) (*Verifier, error) {
	issuerURL := strings.TrimSpace(cfg.IssuerURL)
	if err := validateHTTPURL(issuerURL); err != nil {
		return nil, fmt.Errorf("invalid issuer url: %w", err)
	}
	audience := strings.TrimSpace(cfg.Audience)
	if audience == "" {
		return nil, errors.New("audience is required")
	}
	jwksURL := strings.TrimSpace(cfg.JWKSURL)
	if jwksURL != "" {
		if err := validateHTTPURL(jwksURL); err != nil {
			return nil, fmt.Errorf("invalid jwks url: %w", err)
		}
	}
	userInfoURL := strings.TrimSpace(cfg.UserInfoURL)
	if userInfoURL != "" {
		if err := validateHTTPURL(userInfoURL); err != nil {
			return nil, fmt.Errorf("invalid userinfo url: %w", err)
		}
	}
	if cfg.ClockSkew < 0 {
		return nil, errors.New("clock skew must be >= 0")
	}

	cacheTTL := cfg.CacheTTL
	if cacheTTL <= 0 {
		cacheTTL = defaultJWKSCacheTTL
	}
	httpTimeout := cfg.HTTPTimeout
	if httpTimeout <= 0 {
		httpTimeout = defaultHTTPTimeout
	}
	minRefresh := cfg.MinRefreshInterval
	if minRefresh <= 0 {
		minRefresh = defaultMinRefreshInterval
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: httpTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				// Never forward Authorization headers or trust open/downgrade redirects automatically.
				return http.ErrUseLastResponse
			},
		}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Verifier{
		issuerURL:             issuerURL,
		audience:              audience,
		configuredJWKSURL:     jwksURL,
		configuredUserInfoURL: userInfoURL,
		jwksURL:               jwksURL,
		userInfoURL:           userInfoURL,
		cacheTTL:              cacheTTL,
		clockSkew:             cfg.ClockSkew,
		httpTimeout:           httpTimeout,
		minRefreshInterval:    minRefresh,
		httpClient:            client,
		now:                   nowFn,
	}, nil
}

func validateHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be a valid http or https URL")
	}
	return nil
}

type numericDate int64

func (n *numericDate) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		return errors.New("numericDate must be a number")
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		*n = numericDate(i)
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < -1e18 || f > 1e18 {
		return errors.New("invalid numericDate")
	}
	*n = numericDate(int64(math.Floor(f)))
	return nil
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid"`
}

type rawJWTClaims struct {
	Iss               string          `json:"iss"`
	Sub               string          `json:"sub"`
	Aud               json.RawMessage `json:"aud"`
	Exp               *numericDate    `json:"exp"`
	Nbf               *numericDate    `json:"nbf"`
	Iat               *numericDate    `json:"iat"`
	Email             string          `json:"email"`
	EmailVerified     bool            `json:"email_verified"`
	Name              string          `json:"name"`
	PreferredUsername string          `json:"preferred_username"`
}

// VerifyToken validates signature, issuer, audience, and timestamps of an Authentik JWT.
func (v *Verifier) VerifyToken(ctx context.Context, rawToken string) (domain.OIDCClaims, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" || len(token) > domain.MaxBearerTokenBytes {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}

	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}
	if !isAllowedAlg(hdr.Alg) || !isAllowedTyp(hdr.Typ) {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) == 0 {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}

	claimsBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}
	var raw rawJWTClaims
	if err := json.Unmarshal(claimsBytes, &raw); err != nil {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}
	if err := v.validateStandardClaims(raw); err != nil {
		return domain.OIDCClaims{}, err
	}

	keys, err := v.keysForHeader(ctx, hdr.Kid)
	if err != nil {
		return domain.OIDCClaims{}, err
	}

	signingInput := []byte(parts[0] + "." + parts[1])
	if !verifyWithAnyMatchingKey(keys, hdr.Kid, hdr.Alg, signingInput, sig) {
		if hdr.Kid != "" {
			refreshedKeys, refreshErr := v.refreshKeys(ctx, hdr.Kid, true)
			if refreshErr == nil && verifyWithAnyMatchingKey(refreshedKeys, hdr.Kid, hdr.Alg, signingInput, sig) {
				goto verified
			}
			if refreshErr != nil && !errors.Is(refreshErr, domain.ErrInvalidToken) {
				return domain.OIDCClaims{}, refreshErr
			}
		}
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}

verified:
	fullName := strings.TrimSpace(raw.Name)
	if fullName == "" {
		fullName = strings.TrimSpace(raw.PreferredUsername)
	}
	expTime := time.Unix(int64(*raw.Exp), 0).UTC()
	return domain.NormalizeVerifiedTokenClaims(domain.OIDCClaims{
		Issuer:        raw.Iss,
		Subject:       raw.Sub,
		Email:         raw.Email,
		EmailVerified: raw.EmailVerified,
		FullName:      fullName,
		ExpiresAt:     &expTime,
	})
}

type rawUserInfo struct {
	Sub               string `json:"sub"`
	Email             string `json:"email"`
	EmailVerified     bool   `json:"email_verified"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
}

// FetchUserInfo resolves claims from the OIDC userinfo endpoint during JIT provisioning when the access token omits email.
func (v *Verifier) FetchUserInfo(ctx context.Context, rawAccessToken, expectedSubject string) (domain.OIDCClaims, error) {
	token := strings.TrimSpace(rawAccessToken)
	if token == "" || strings.TrimSpace(expectedSubject) == "" {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}

	userInfoURL, err := v.resolveUserInfoURL(ctx)
	if err != nil {
		return domain.OIDCClaims{}, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, v.httpTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, userInfoURL, nil)
	if err != nil {
		return domain.OIDCClaims{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := v.httpClient.Do(req)
	if err != nil {
		return domain.OIDCClaims{}, fmt.Errorf("fetch oidc userinfo: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}
	if resp.StatusCode != http.StatusOK {
		return domain.OIDCClaims{}, fmt.Errorf("fetch oidc userinfo: unexpected status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOIDCResponseBytes+1))
	if err != nil {
		return domain.OIDCClaims{}, fmt.Errorf("read oidc userinfo: %w", err)
	}
	if len(body) > maxOIDCResponseBytes {
		return domain.OIDCClaims{}, errors.New("oidc userinfo response exceeded size limit")
	}

	var ui rawUserInfo
	if err := json.Unmarshal(body, &ui); err != nil {
		return domain.OIDCClaims{}, fmt.Errorf("decode oidc userinfo: %w", err)
	}
	if strings.TrimSpace(ui.Sub) != strings.TrimSpace(expectedSubject) {
		return domain.OIDCClaims{}, domain.ErrInvalidToken
	}

	fullName := strings.TrimSpace(ui.Name)
	if fullName == "" {
		fullName = strings.TrimSpace(ui.PreferredUsername)
	}
	return domain.OIDCClaims{
		Issuer:        v.issuerURL,
		Subject:       ui.Sub,
		Email:         ui.Email,
		EmailVerified: ui.EmailVerified,
		FullName:      fullName,
	}, nil
}

func (v *Verifier) resolveUserInfoURL(ctx context.Context) (string, error) {
	v.mu.RLock()
	uiURL := v.userInfoURL
	v.mu.RUnlock()
	if uiURL != "" {
		return uiURL, nil
	}

	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()

	v.mu.RLock()
	uiURL = v.userInfoURL
	v.mu.RUnlock()
	if uiURL != "" {
		return uiURL, nil
	}

	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), v.httpTimeout)
	defer cancel()

	doc, err := v.fetchDiscoveryDoc(fetchCtx)
	if err != nil {
		return "", fmt.Errorf("oidc discovery for userinfo: %w", err)
	}
	if doc.UserInfoEndpoint == "" {
		return "", errors.New("oidc discovery document missing userinfo_endpoint")
	}

	v.mu.Lock()
	if v.userInfoURL == "" {
		v.userInfoURL = doc.UserInfoEndpoint
	}
	if v.jwksURL == "" && doc.JWKSURI != "" {
		v.jwksURL = doc.JWKSURI
	}
	resolved := v.userInfoURL
	v.mu.Unlock()
	return resolved, nil
}

func (v *Verifier) validateStandardClaims(raw rawJWTClaims) error {
	if raw.Iss != v.issuerURL {
		return domain.ErrInvalidToken
	}
	if !containsAudience(raw.Aud, v.audience) {
		return domain.ErrInvalidToken
	}
	if strings.TrimSpace(raw.Sub) == "" {
		return domain.ErrInvalidToken
	}
	if raw.Exp == nil || int64(*raw.Exp) <= 0 {
		return domain.ErrInvalidToken
	}

	nowUnix := v.now().UTC().Unix()
	skew := int64(v.clockSkew.Seconds())
	exp := int64(*raw.Exp)
	if nowUnix >= exp+skew {
		return domain.ErrInvalidToken
	}
	if raw.Nbf != nil {
		nbf := int64(*raw.Nbf)
		if exp <= nbf || nowUnix+skew < nbf {
			return domain.ErrInvalidToken
		}
	}
	if raw.Iat != nil && int64(*raw.Iat) > nowUnix+skew {
		return domain.ErrInvalidToken
	}
	return nil
}

func containsAudience(raw json.RawMessage, expected string) bool {
	if len(raw) == 0 {
		return false
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == expected
	}
	var multi []string
	if err := json.Unmarshal(raw, &multi); err == nil {
		for _, a := range multi {
			if a == expected {
				return true
			}
		}
	}
	return false
}

func isAllowedAlg(alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "EdDSA":
		return true
	default:
		return false
	}
}

func isAllowedTyp(typ string) bool {
	t := strings.ToLower(strings.TrimSpace(typ))
	return t == "" || t == "jwt" || t == "at+jwt" || t == "application/at+jwt"
}

func (v *Verifier) keysForHeader(ctx context.Context, kid string) ([]jwkKey, error) {
	now := v.now().UTC()
	v.mu.RLock()
	cached := v.keys
	fresh := len(cached) > 0 && now.Before(v.expiresAt)
	hasKid := kid == "" || hasKeyID(cached, kid)
	v.mu.RUnlock()

	if fresh && hasKid {
		return cached, nil
	}
	if !fresh {
		return v.refreshKeys(ctx, kid, false)
	}
	return cached, nil
}

func (v *Verifier) refreshKeys(ctx context.Context, missingKid string, onMiss bool) ([]jwkKey, error) {
	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()

	now := v.now().UTC()
	v.mu.RLock()
	cached := v.keys
	fresh := len(cached) > 0 && now.Before(v.expiresAt)
	jwksURL := v.jwksURL
	lastAttempt := v.lastAttempt
	lastErr := v.lastErr
	v.mu.RUnlock()

	if fresh && (!onMiss || (missingKid != "" && hasKeyID(cached, missingKid))) {
		return cached, nil
	}
	if !lastAttempt.IsZero() && now.Sub(lastAttempt) < v.minRefreshInterval {
		if onMiss {
			return nil, domain.ErrInvalidToken
		}
		if lastErr != nil {
			return nil, lastErr
		}
	}

	// Detach caller cancellation so one aborted HTTP request cannot cancel shared JWKS refresh.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), v.httpTimeout)
	defer cancel()

	var discoveredUI string
	if jwksURL == "" {
		doc, err := v.fetchDiscoveryDoc(fetchCtx)
		if err != nil {
			wrapped := fmt.Errorf("oidc discovery: %w", err)
			v.mu.Lock()
			v.lastAttempt = now
			v.lastErr = wrapped
			v.mu.Unlock()
			return nil, wrapped
		}
		jwksURL = doc.JWKSURI
		discoveredUI = doc.UserInfoEndpoint
	}

	keys, err := v.fetchJWKS(fetchCtx, jwksURL)
	if err != nil && v.configuredJWKSURL == "" {
		if redirDoc, discErr := v.fetchDiscoveryDoc(fetchCtx); discErr == nil && redirDoc.JWKSURI != jwksURL {
			if retryKeys, retryErr := v.fetchJWKS(fetchCtx, redirDoc.JWKSURI); retryErr == nil {
				jwksURL = redirDoc.JWKSURI
				if redirDoc.UserInfoEndpoint != "" {
					discoveredUI = redirDoc.UserInfoEndpoint
				}
				keys = retryKeys
				err = nil
			}
		}
	}
	if err != nil {
		wrapped := fmt.Errorf("fetch jwks: %w", err)
		v.mu.Lock()
		v.lastAttempt = now
		v.lastErr = wrapped
		v.mu.Unlock()
		return nil, wrapped
	}

	v.mu.Lock()
	v.keys = keys
	v.jwksURL = jwksURL
	if v.configuredUserInfoURL == "" && discoveredUI != "" {
		v.userInfoURL = discoveredUI
	}
	v.lastAttempt = now
	v.lastErr = nil
	v.expiresAt = now.Add(v.cacheTTL)
	v.mu.Unlock()
	return keys, nil
}

type discoveryDoc struct {
	Issuer           string `json:"issuer"`
	JWKSURI          string `json:"jwks_uri"`
	UserInfoEndpoint string `json:"userinfo_endpoint"`
}

func (v *Verifier) fetchDiscoveryDoc(ctx context.Context) (discoveryDoc, error) {
	discoveryURL := strings.TrimRight(v.issuerURL, "/") + "/.well-known/openid-configuration"
	body, err := v.httpGetJSON(ctx, discoveryURL)
	if err != nil {
		return discoveryDoc{}, err
	}
	var doc discoveryDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return discoveryDoc{}, fmt.Errorf("decode discovery document: %w", err)
	}
	if doc.Issuer != v.issuerURL {
		return discoveryDoc{}, fmt.Errorf("discovery issuer mismatch: got %q", doc.Issuer)
	}
	if err := validateHTTPURL(doc.JWKSURI); err != nil {
		return discoveryDoc{}, fmt.Errorf("invalid discovery jwks_uri: %w", err)
	}
	if strings.TrimSpace(doc.UserInfoEndpoint) != "" {
		if err := validateHTTPURL(doc.UserInfoEndpoint); err != nil {
			return discoveryDoc{}, fmt.Errorf("invalid discovery userinfo_endpoint: %w", err)
		}
	}
	return doc, nil
}

type jwksDoc struct {
	Keys []rawJWK `json:"keys"`
}

type rawJWK struct {
	Kty    string   `json:"kty"`
	Use    string   `json:"use"`
	KeyOps []string `json:"key_ops"`
	Alg    string   `json:"alg"`
	Kid    string   `json:"kid"`
	N      string   `json:"n"`
	E      string   `json:"e"`
	Crv    string   `json:"crv"`
	X      string   `json:"x"`
	Y      string   `json:"y"`
}

func (v *Verifier) fetchJWKS(ctx context.Context, jwksURL string) ([]jwkKey, error) {
	body, err := v.httpGetJSON(ctx, jwksURL)
	if err != nil {
		return nil, err
	}
	var doc jwksDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("decode jwks: %w", err)
	}
	keys := make([]jwkKey, 0, len(doc.Keys))
	for _, rk := range doc.Keys {
		if rk.Use != "" && rk.Use != "sig" {
			continue
		}
		if len(rk.KeyOps) > 0 && !containsString(rk.KeyOps, "verify") {
			continue
		}
		pub, ok := parsePublicJWK(rk)
		if !ok {
			continue
		}
		keys = append(keys, jwkKey{
			kid: rk.Kid,
			alg: rk.Alg,
			kty: rk.Kty,
			pub: pub,
		})
	}
	if len(keys) == 0 {
		return nil, errors.New("jwks contains no usable verification keys")
	}
	return keys, nil
}

func (v *Verifier) httpGetJSON(ctx context.Context, targetURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected http status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxOIDCResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxOIDCResponseBytes {
		return nil, errors.New("oidc response exceeded size limit")
	}
	return data, nil
}

func parsePublicJWK(rk rawJWK) (any, bool) {
	switch rk.Kty {
	case "RSA":
		nBytes, err := base64.RawURLEncoding.DecodeString(rk.N)
		if err != nil || len(nBytes) == 0 {
			return nil, false
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(rk.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 8 {
			return nil, false
		}
		n := new(big.Int).SetBytes(nBytes)
		if n.BitLen() < minRSAModulusBits {
			return nil, false
		}
		eVal := new(big.Int).SetBytes(eBytes)
		if !eVal.IsInt64() || eVal.Int64() < 3 || eVal.Int64() > int64(^uint32(0)) || eVal.Bit(0) == 0 {
			return nil, false
		}
		return &rsa.PublicKey{N: n, E: int(eVal.Int64())}, true

	case "EC":
		var (
			curve     elliptic.Curve
			ecdhCurve ecdh.Curve
			coordSize int
		)
		switch rk.Crv {
		case "P-256":
			curve = elliptic.P256()
			ecdhCurve = ecdh.P256()
			coordSize = 32
		case "P-384":
			curve = elliptic.P384()
			ecdhCurve = ecdh.P384()
			coordSize = 48
		case "P-521":
			curve = elliptic.P521()
			ecdhCurve = ecdh.P521()
			coordSize = 66
		default:
			return nil, false
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(rk.X)
		if err != nil || len(xBytes) == 0 || len(xBytes) > coordSize {
			return nil, false
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(rk.Y)
		if err != nil || len(yBytes) == 0 || len(yBytes) > coordSize {
			return nil, false
		}
		// Validate point lies on curve using crypto/ecdh uncompressed encoding.
		uncompressed := make([]byte, 1+2*coordSize)
		uncompressed[0] = 0x04
		copy(uncompressed[1+coordSize-len(xBytes):1+coordSize], xBytes)
		copy(uncompressed[1+2*coordSize-len(yBytes):], yBytes)
		if _, err := ecdhCurve.NewPublicKey(uncompressed); err != nil {
			return nil, false
		}
		return &ecdsa.PublicKey{
			Curve: curve,
			X:     new(big.Int).SetBytes(xBytes),
			Y:     new(big.Int).SetBytes(yBytes),
		}, true

	case "OKP":
		if rk.Crv != "Ed25519" {
			return nil, false
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(rk.X)
		if err != nil || len(xBytes) != ed25519.PublicKeySize {
			return nil, false
		}
		return ed25519.PublicKey(xBytes), true

	default:
		return nil, false
	}
}

func hasKeyID(keys []jwkKey, kid string) bool {
	for _, k := range keys {
		if k.kid == kid {
			return true
		}
	}
	return false
}

func verifyWithAnyMatchingKey(keys []jwkKey, kid, alg string, signingInput, sig []byte) bool {
	if kid == "" {
		var matches []jwkKey
		for _, k := range keys {
			if k.alg != "" && k.alg != alg {
				continue
			}
			if keyCompatibleWithAlg(k.pub, alg) {
				matches = append(matches, k)
			}
		}
		if len(matches) != 1 {
			return false
		}
		return verifySignature(matches[0].pub, alg, signingInput, sig)
	}

	for _, k := range keys {
		if k.kid != kid {
			continue
		}
		if k.alg != "" && k.alg != alg {
			continue
		}
		if verifySignature(k.pub, alg, signingInput, sig) {
			return true
		}
	}
	return false
}

func keyCompatibleWithAlg(pub any, alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512":
		_, ok := pub.(*rsa.PublicKey)
		return ok
	case "ES256":
		ec, ok := pub.(*ecdsa.PublicKey)
		return ok && ec.Curve == elliptic.P256()
	case "ES384":
		ec, ok := pub.(*ecdsa.PublicKey)
		return ok && ec.Curve == elliptic.P384()
	case "ES512":
		ec, ok := pub.(*ecdsa.PublicKey)
		return ok && ec.Curve == elliptic.P521()
	case "EdDSA":
		_, ok := pub.(ed25519.PublicKey)
		return ok
	default:
		return false
	}
}

func verifySignature(pub any, alg string, signingInput, sig []byte) bool {
	switch alg {
	case "RS256":
		return verifyRSA(pub, crypto.SHA256, sha256.New(), signingInput, sig)
	case "RS384":
		return verifyRSA(pub, crypto.SHA384, sha512.New384(), signingInput, sig)
	case "RS512":
		return verifyRSA(pub, crypto.SHA512, sha512.New(), signingInput, sig)
	case "ES256":
		return verifyECDSA(pub, elliptic.P256(), 32, sha256.New(), signingInput, sig)
	case "ES384":
		return verifyECDSA(pub, elliptic.P384(), 48, sha512.New384(), signingInput, sig)
	case "ES512":
		return verifyECDSA(pub, elliptic.P521(), 66, sha512.New(), signingInput, sig)
	case "EdDSA":
		edPub, ok := pub.(ed25519.PublicKey)
		return ok && ed25519.Verify(edPub, signingInput, sig)
	default:
		return false
	}
}

func verifyRSA(pub any, hashID crypto.Hash, h hash.Hash, signingInput, sig []byte) bool {
	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return false
	}
	_, _ = h.Write(signingInput)
	return rsa.VerifyPKCS1v15(rsaPub, hashID, h.Sum(nil), sig) == nil
}

func verifyECDSA(pub any, expectedCurve elliptic.Curve, coordSize int, h hash.Hash, signingInput, sig []byte) bool {
	ecPub, ok := pub.(*ecdsa.PublicKey)
	if !ok || ecPub.Curve != expectedCurve || len(sig) != 2*coordSize {
		return false
	}
	_, _ = h.Write(signingInput)
	r := new(big.Int).SetBytes(sig[:coordSize])
	s := new(big.Int).SetBytes(sig[coordSize:])
	return ecdsa.Verify(ecPub, h.Sum(nil), r, s)
}

func containsString(items []string, target string) bool {
	for _, it := range items {
		if it == target {
			return true
		}
	}
	return false
}
