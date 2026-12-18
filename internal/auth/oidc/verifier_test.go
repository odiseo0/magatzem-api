package oidc_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/auth/oidc"
)

type mockAuthentikServer struct {
	server       *httptest.Server
	issuer       string
	mu           sync.RWMutex
	keys         []map[string]any
	jwksStatus   int
	jwksBlockCh  chan struct{}
	jwksCalls    atomic.Int64
	userInfoResp map[string]any
	userInfoCode int
}

func newMockAuthentikServer(t *testing.T, slug string) *mockAuthentikServer {
	t.Helper()
	m := &mockAuthentikServer{
		jwksStatus:   http.StatusOK,
		userInfoCode: http.StatusOK,
	}
	mux := http.NewServeMux()
	prefix := "/application/o/" + slug
	mux.HandleFunc("GET "+prefix+"/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 m.issuer,
			"jwks_uri":               m.issuer + "jwks/",
			"userinfo_endpoint":      m.issuer + "userinfo/",
			"authorization_endpoint": m.server.URL + "/application/o/authorize/",
			"token_endpoint":         m.server.URL + "/application/o/token/",
		})
	})
	mux.HandleFunc("GET "+prefix+"/jwks/", func(w http.ResponseWriter, _ *http.Request) {
		m.jwksCalls.Add(1)
		m.mu.RLock()
		blockCh := m.jwksBlockCh
		status := m.jwksStatus
		keys := append([]map[string]any(nil), m.keys...)
		m.mu.RUnlock()

		if blockCh != nil {
			<-blockCh
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	mux.HandleFunc("GET "+prefix+"/userinfo/", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.RLock()
		code := m.userInfoCode
		resp := m.userInfoResp
		m.mu.RUnlock()
		if code == http.StatusFound || code == http.StatusMovedPermanently {
			w.Header().Set("Location", "https://evil.example.com/steal-token")
			w.WriteHeader(code)
			return
		}
		if code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	m.issuer = m.server.URL + prefix + "/"
	return m
}

func (m *mockAuthentikServer) setKeys(keys ...map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append([]map[string]any(nil), keys...)
}

func rsaPublicJWK(kid, alg string, pub *rsa.PublicKey) map[string]any {
	eBytes := make([]byte, 4)
	eVal := uint32(pub.E)
	eBytes[0] = byte(eVal >> 24)
	eBytes[1] = byte(eVal >> 16)
	eBytes[2] = byte(eVal >> 8)
	eBytes[3] = byte(eVal)
	for len(eBytes) > 1 && eBytes[0] == 0 {
		eBytes = eBytes[1:]
	}
	return map[string]any{
		"kty": "RSA", "use": "sig", "alg": alg, "kid": kid,
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(eBytes),
	}
}

func ecPublicJWK(kid, alg string, pub *ecdsa.PublicKey) map[string]any {
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	pub.X.FillBytes(xBytes)
	pub.Y.FillBytes(yBytes)
	return map[string]any{
		"kty": "EC", "use": "sig", "alg": alg, "kid": kid, "crv": "P-256",
		"x": base64.RawURLEncoding.EncodeToString(xBytes),
		"y": base64.RawURLEncoding.EncodeToString(yBytes),
	}
}

func edPublicJWK(kid string, pub ed25519.PublicKey) map[string]any {
	return map[string]any{
		"kty": "OKP", "use": "sig", "alg": "EdDSA", "kid": kid, "crv": "Ed25519",
		"x": base64.RawURLEncoding.EncodeToString(pub),
	}
}

func signRSAJWT(t *testing.T, priv *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hRaw, _ := json.Marshal(header)
	cRaw, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hRaw) + "." + base64.RawURLEncoding.EncodeToString(cRaw)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("rsa sign: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func signES256JWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hRaw, _ := json.Marshal(header)
	cRaw, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hRaw) + "." + base64.RawURLEncoding.EncodeToString(cRaw)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func signEdDSA(t *testing.T, priv ed25519.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hRaw, _ := json.Marshal(header)
	cRaw, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hRaw) + "." + base64.RawURLEncoding.EncodeToString(cRaw)
	sig := ed25519.Sign(priv, []byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestVerifierRS256ES256EdDSARotationAndRejections(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 5, 0, 0, 0, time.UTC)

	if _, err := oidc.NewVerifier(oidc.Config{
		IssuerURL: "https://auth.example.com/application/o/magatzem/",
		Audience:  "aud",
		ClockSkew: -time.Second,
	}); err == nil {
		t.Fatal("expected negative ClockSkew to be rejected")
	}

	rsaPriv1, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaPriv2, _ := rsa.GenerateKey(rand.Reader, 2048)
	ecPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	edPub, edPriv, _ := ed25519.GenerateKey(rand.Reader)

	srv := newMockAuthentikServer(t, "magatzem")
	srv.setKeys(
		rsaPublicJWK("kid-rsa-1", "RS256", &rsaPriv1.PublicKey),
		ecPublicJWK("kid-ec-1", "ES256", &ecPriv.PublicKey),
		edPublicJWK("kid-ed-1", edPub),
	)

	var clockMu sync.RWMutex
	currentNow := now
	getNow := func() time.Time {
		clockMu.RLock()
		defer clockMu.RUnlock()
		return currentNow
	}

	verifier, err := oidc.NewVerifier(oidc.Config{
		IssuerURL:          srv.issuer,
		Audience:           "magatzem-client",
		CacheTTL:           15 * time.Minute,
		ClockSkew:          30 * time.Second,
		MinRefreshInterval: 10 * time.Second,
		Now:                getNow,
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	// 1. Stock Authentik access_token WITHOUT email/name, float NumericDate exp/nbf/iat, typ="at+jwt".
	stockTok := signRSAJWT(t, rsaPriv1, map[string]any{
		"alg": "RS256", "typ": "at+jwt", "kid": "kid-rsa-1",
	}, map[string]any{
		"iss": srv.issuer,
		"aud": "magatzem-client",
		"sub": "authk-stock-user-1",
		"iat": float64(currentNow.Unix()) + 0.75,
		"nbf": float64(currentNow.Unix()) + 0.25,
		"exp": float64(currentNow.Add(15*time.Minute).Unix()) + 0.9,
	})
	claims, err := verifier.VerifyToken(ctx, stockTok)
	if err != nil {
		t.Fatalf("VerifyToken stock Authentik access_token: %v", err)
	}
	if claims.Subject != "authk-stock-user-1" || claims.Email != "" {
		t.Fatalf("unexpected stock claims: %+v", claims)
	}

	// 2. FetchUserInfo succeeds on matching sub, rejects sub mismatch, maps 401 -> ErrInvalidToken, rejects 302 redirect.
	srv.mu.Lock()
	srv.userInfoCode = http.StatusOK
	srv.userInfoResp = map[string]any{
		"sub": "authk-stock-user-1", "email": "stock@magatzem.test", "email_verified": true, "preferred_username": "operario.stock",
	}
	srv.mu.Unlock()
	uiClaims, err := verifier.FetchUserInfo(ctx, stockTok, "authk-stock-user-1")
	if err != nil {
		t.Fatalf("FetchUserInfo: %v", err)
	}
	if uiClaims.Email != "stock@magatzem.test" || !uiClaims.EmailVerified || uiClaims.FullName != "operario.stock" {
		t.Fatalf("unexpected userinfo claims: %+v", uiClaims)
	}
	if _, err := verifier.FetchUserInfo(ctx, stockTok, "different-sub"); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken on userinfo sub mismatch, got %v", err)
	}
	srv.mu.Lock()
	srv.userInfoCode = http.StatusFound
	srv.mu.Unlock()
	if _, err := verifier.FetchUserInfo(ctx, stockTok, "authk-stock-user-1"); err == nil {
		t.Fatal("expected HTTP 302 redirect to be rejected without following")
	}
	srv.mu.Lock()
	srv.userInfoCode = http.StatusUnauthorized
	srv.mu.Unlock()
	if _, err := verifier.FetchUserInfo(ctx, stockTok, "authk-stock-user-1"); !errors.Is(err, domain.ErrInvalidToken) {
		t.Fatalf("expected 401 from userinfo to return ErrInvalidToken, got %v", err)
	}

	// 3. ES256 and EdDSA hit JWKS cache cleanly.
	callsBefore := srv.jwksCalls.Load()
	ecTok := signES256JWT(t, ecPriv, map[string]any{"alg": "ES256", "typ": "JWT", "kid": "kid-ec-1"}, map[string]any{
		"iss": srv.issuer, "aud": []string{"other", "magatzem-client"}, "sub": "u-ec", "exp": currentNow.Add(10 * time.Minute).Unix(),
	})
	if _, err := verifier.VerifyToken(ctx, ecTok); err != nil {
		t.Fatalf("VerifyToken ES256: %v", err)
	}
	edTok := signEdDSA(t, edPriv, map[string]any{"alg": "EdDSA", "typ": "JWT", "kid": "kid-ed-1"}, map[string]any{
		"iss": srv.issuer, "aud": "magatzem-client", "sub": "u-ed", "exp": currentNow.Add(10 * time.Minute).Unix(),
	})
	if _, err := verifier.VerifyToken(ctx, edTok); err != nil {
		t.Fatalf("VerifyToken EdDSA: %v", err)
	}
	if srv.jwksCalls.Load() != callsBefore {
		t.Fatalf("expected cached JWKS hits, calls went from %d to %d", callsBefore, srv.jwksCalls.Load())
	}

	// 4. Slow unknown-kid refresh does NOT block concurrent cached-key readers!
	clockMu.Lock()
	currentNow = currentNow.Add(15 * time.Second) // past MinRefreshInterval
	clockMu.Unlock()

	srv.mu.Lock()
	srv.keys = append(srv.keys, rsaPublicJWK("kid-rsa-2", "RS256", &rsaPriv2.PublicKey))
	blockCh := make(chan struct{})
	srv.jwksBlockCh = blockCh
	srv.mu.Unlock()

	rotatedTok := signRSAJWT(t, rsaPriv2, map[string]any{"alg": "RS256", "typ": "JWT", "kid": "kid-rsa-2"}, map[string]any{
		"iss": srv.issuer, "aud": "magatzem-client", "sub": "u-rot", "exp": currentNow.Add(10 * time.Minute).Unix(),
	})
	rotDone := make(chan error, 1)
	go func() {
		_, err := verifier.VerifyToken(ctx, rotatedTok)
		rotDone <- err
	}()

	// While rotatedTok's HTTP fetch is blocked on blockCh, stockTok (cached kid) must verify immediately!
	fastDone := make(chan error, 1)
	go func() {
		_, err := verifier.VerifyToken(ctx, stockTok)
		fastDone <- err
	}()
	select {
	case err := <-fastDone:
		if err != nil {
			t.Fatalf("cached VerifyToken failed while slow refresh in flight: %v", err)
		}
	case <-time.After(1 * time.Second):
		close(blockCh)
		t.Fatal("cached VerifyToken was blocked by slow JWKS HTTP refresh")
	}

	close(blockCh)
	srv.mu.Lock()
	srv.jwksBlockCh = nil
	srv.mu.Unlock()
	if err := <-rotDone; err != nil {
		t.Fatalf("rotated VerifyToken failed: %v", err)
	}

	// 5. Rejections: alg=none, HS256, wrong iss, wrong aud, expired, future nbf, tampered sig.
	signHS256 := func(h, c map[string]any) string {
		hr, _ := json.Marshal(h)
		cr, _ := json.Marshal(c)
		in := base64.RawURLEncoding.EncodeToString(hr) + "." + base64.RawURLEncoding.EncodeToString(cr)
		mac := hmac.New(sha256.New, []byte("secret"))
		_, _ = mac.Write([]byte(in))
		return in + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	tamperedParts := strings.Split(rotatedTok, ".")
	tampered := tamperedParts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"`+srv.issuer+`","aud":"magatzem-client","sub":"evil","exp":9999999999}`)) + "." + tamperedParts[2]

	badTokens := []struct {
		name string
		tok  string
	}{
		{"wrong issuer", signRSAJWT(t, rsaPriv2, map[string]any{"alg": "RS256", "kid": "kid-rsa-2"}, map[string]any{
			"iss": "https://evil.test/", "aud": "magatzem-client", "sub": "u", "exp": currentNow.Add(time.Minute).Unix(),
		})},
		{"wrong audience", signRSAJWT(t, rsaPriv2, map[string]any{"alg": "RS256", "kid": "kid-rsa-2"}, map[string]any{
			"iss": srv.issuer, "aud": "wrong-client", "sub": "u", "exp": currentNow.Add(time.Minute).Unix(),
		})},
		{"expired past skew", signRSAJWT(t, rsaPriv2, map[string]any{"alg": "RS256", "kid": "kid-rsa-2"}, map[string]any{
			"iss": srv.issuer, "aud": "magatzem-client", "sub": "u", "exp": currentNow.Add(-60 * time.Second).Unix(),
		})},
		{"future nbf", signRSAJWT(t, rsaPriv2, map[string]any{"alg": "RS256", "kid": "kid-rsa-2"}, map[string]any{
			"iss": srv.issuer, "aud": "magatzem-client", "sub": "u", "nbf": currentNow.Add(120 * time.Second).Unix(), "exp": currentNow.Add(300 * time.Second).Unix(),
		})},
		{"alg none", signHS256(map[string]any{"alg": "none", "typ": "JWT"}, map[string]any{
			"iss": srv.issuer, "aud": "magatzem-client", "sub": "u", "exp": currentNow.Add(time.Minute).Unix(),
		})},
		{"alg HS256", signHS256(map[string]any{"alg": "HS256", "typ": "JWT", "kid": "kid-rsa-2"}, map[string]any{
			"iss": srv.issuer, "aud": "magatzem-client", "sub": "u", "exp": currentNow.Add(time.Minute).Unix(),
		})},
		{"tampered signature", tampered},
	}
	for _, tc := range badTokens {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := verifier.VerifyToken(ctx, tc.tok); !errors.Is(err, domain.ErrInvalidToken) {
				t.Fatalf("got %v, want ErrInvalidToken", err)
			}
		})
	}
}

func TestVerifierDirectJWKSAndFailureBackoff(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	rsaPriv, _ := rsa.GenerateKey(rand.Reader, 2048)

	srv := newMockAuthentikServer(t, "direct")
	srv.setKeys(rsaPublicJWK("k1", "RS256", &rsaPriv.PublicKey))

	// Direct JWKS URL mode + outage backoff test.
	srv.mu.Lock()
	srv.jwksStatus = http.StatusBadGateway
	srv.mu.Unlock()

	cur := now
	verifier, err := oidc.NewVerifier(oidc.Config{
		IssuerURL:          srv.issuer,
		Audience:           "direct-aud",
		JWKSURL:            srv.issuer + "jwks/",
		MinRefreshInterval: 30 * time.Second,
		Now:                func() time.Time { return cur },
	})
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	tok := signRSAJWT(t, rsaPriv, map[string]any{"alg": "RS256", "kid": "k1"}, map[string]any{
		"iss": srv.issuer, "aud": "direct-aud", "sub": "direct-u", "exp": cur.Add(5 * time.Minute).Unix(),
	})

	if _, err := verifier.VerifyToken(ctx, tok); err == nil {
		t.Fatal("expected initial 502 error")
	}
	callsAfterFirstFail := srv.jwksCalls.Load()
	if _, err := verifier.VerifyToken(ctx, tok); err == nil {
		t.Fatal("expected backoff error")
	}
	if srv.jwksCalls.Load() != callsAfterFirstFail {
		t.Fatalf("expected failure backoff to skip HTTP call, calls=%d vs %d", srv.jwksCalls.Load(), callsAfterFirstFail)
	}

	// Recover after backoff window.
	srv.mu.Lock()
	srv.jwksStatus = http.StatusOK
	srv.mu.Unlock()
	cur = cur.Add(35 * time.Second)
	if _, err := verifier.VerifyToken(ctx, tok); err != nil {
		t.Fatalf("expected recovery after MinRefreshInterval: %v", err)
	}
}
