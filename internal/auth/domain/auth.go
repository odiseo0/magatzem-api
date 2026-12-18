package domain

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
)

const (
	argon2Time      uint32 = 3
	argon2MemoryKiB uint32 = 64 * 1024
	argon2Threads   uint8  = 4
	argon2KeyLen    uint32 = 32
	argon2SaltLen          = 16

	maxArgon2MemoryKiB uint32 = 256 * 1024
	maxArgon2Time      uint32 = 10
	maxArgon2Threads   uint8  = 8

	MaxEmailBytes       = 320
	MaxPasswordBytes    = 1024
	MaxBearerTokenBytes = 4096

	jwtIssuer = "magatzem-api"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrInvalidToken       = errors.New("invalid or expired token")
	ErrValidation         = errors.New("validation error")
)

// User represents a human account in magatzem.users.
type User struct {
	ID           uuid.UUID
	Email        string
	PasswordHash string
	FullName     string
	Status       string
}

// RefreshTokenRecord represents a persisted rotating refresh token.
type RefreshTokenRecord struct {
	ID            uuid.UUID
	UserID        uuid.UUID
	TokenHash     string
	RotatedFromID *uuid.UUID
	ExpiresAt     time.Time
	RevokedAt     *time.Time
	CreatedAt     time.Time
}

// TokenPair is returned by login and refresh flows.
type TokenPair struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	TokenType    string `json:"tokenType"`
	ExpiresIn    int64  `json:"expiresIn"`
}

var (
	dummyHashOnce sync.Once
	dummyHashVal  string
)

// DummyPasswordHash returns a valid Argon2id PHC hash for constant-time rejection when a user is absent.
func DummyPasswordHash() string {
	dummyHashOnce.Do(func() {
		h, err := HashPassword("magatzem-constant-time-dummy-password")
		if err != nil {
			dummyHashVal = "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
			return
		}
		dummyHashVal = h
	})
	return dummyHashVal
}

// HashPassword hashes password using Argon2id (RFC 9106 constrained-memory standard profile).
// Source: https://pkg.go.dev/golang.org/x/crypto/argon2#IDKey
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("%w: password must not be empty", ErrValidation)
	}
	if len(password) > MaxPasswordBytes {
		return "", fmt.Errorf("%w: password exceeds maximum length", ErrValidation)
	}
	salt := make([]byte, argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	sum := argon2.IDKey([]byte(password), salt, argon2Time, argon2MemoryKiB, argon2Threads, argon2KeyLen)
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Sum := base64.RawStdEncoding.EncodeToString(sum)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2MemoryKiB, argon2Time, argon2Threads, b64Salt, b64Sum), nil
}

// VerifyPassword compares password against a PHC-formatted Argon2id hash in constant time.
func VerifyPassword(password, encoded string) (bool, error) {
	if password == "" || len(password) > MaxPasswordBytes {
		return false, nil
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errors.New("unsupported password hash format")
	}
	if parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return false, errors.New("unsupported argon2 version")
	}

	mem, t, p, err := parseArgon2Params(parts[3])
	if err != nil {
		return false, err
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false, errors.New("invalid password hash salt")
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expected) < 16 || len(expected) > 128 {
		return false, errors.New("invalid password hash digest")
	}

	actual := argon2.IDKey([]byte(password), salt, t, mem, p, uint32(len(expected)))
	return subtle.ConstantTimeCompare(actual, expected) == 1, nil
}

func parseArgon2Params(raw string) (mem uint32, t uint32, p uint8, err error) {
	pairs := strings.Split(raw, ",")
	if len(pairs) != 3 {
		return 0, 0, 0, errors.New("malformed argon2 params")
	}
	var seenM, seenT, seenP bool
	for _, kv := range pairs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return 0, 0, 0, errors.New("malformed argon2 params")
		}
		n, parseErr := strconv.ParseUint(v, 10, 32)
		if parseErr != nil {
			return 0, 0, 0, errors.New("malformed argon2 numeric param")
		}
		switch k {
		case "m":
			if seenM {
				return 0, 0, 0, errors.New("duplicate argon2 m param")
			}
			seenM = true
			mem = uint32(n)
		case "t":
			if seenT {
				return 0, 0, 0, errors.New("duplicate argon2 t param")
			}
			seenT = true
			t = uint32(n)
		case "p":
			if seenP {
				return 0, 0, 0, errors.New("duplicate argon2 p param")
			}
			if n > 255 {
				return 0, 0, 0, errors.New("invalid argon2 parallelism")
			}
			seenP = true
			p = uint8(n)
		default:
			return 0, 0, 0, errors.New("unknown argon2 param")
		}
	}
	if !seenM || !seenT || !seenP || mem == 0 || mem > maxArgon2MemoryKiB || t == 0 || t > maxArgon2Time || p == 0 || p > maxArgon2Threads {
		return 0, 0, 0, errors.New("argon2 params out of safe bounds")
	}
	return mem, t, p, nil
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

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	Iss string `json:"iss"`
	Sub string `json:"sub"`
	Iat int64  `json:"iat"`
	Nbf int64  `json:"nbf"`
	Exp int64  `json:"exp"`
}

// IssueAccessToken signs an HS256 JWT for userID valid for ttl starting at now.
func IssueAccessToken(secret []byte, userID uuid.UUID, ttl time.Duration, now time.Time) (string, error) {
	if len(secret) == 0 {
		return "", errors.New("jwt secret is empty")
	}
	if ttl <= 0 {
		return "", errors.New("jwt ttl must be > 0")
	}
	if userID.Version() != 7 || userID.Variant() != uuid.RFC4122 {
		return "", fmt.Errorf("%w: user id must be UUIDv7", ErrValidation)
	}

	hdrBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	utcNow := now.UTC()
	claimsBytes, err := json.Marshal(jwtClaims{
		Iss: jwtIssuer,
		Sub: userID.String(),
		Iat: utcNow.Unix(),
		Nbf: utcNow.Unix(),
		Exp: utcNow.Add(ttl).Unix(),
	})
	if err != nil {
		return "", err
	}

	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimsBytes)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

// VerifyAccessToken validates an HS256 JWT and returns the UUIDv7 subject ID.
func VerifyAccessToken(secret []byte, token string, now time.Time) (uuid.UUID, error) {
	if len(secret) == 0 || token == "" || len(token) > MaxBearerTokenBytes {
		return uuid.Nil, ErrInvalidToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return uuid.Nil, ErrInvalidToken
	}

	hdrRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return uuid.Nil, ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil {
		return uuid.Nil, ErrInvalidToken
	}
	if hdr.Alg != "HS256" || hdr.Typ != "JWT" {
		return uuid.Nil, ErrInvalidToken
	}

	sigRaw, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return uuid.Nil, ErrInvalidToken
	}
	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(signingInput))
	if !hmac.Equal(sigRaw, mac.Sum(nil)) {
		return uuid.Nil, ErrInvalidToken
	}

	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return uuid.Nil, ErrInvalidToken
	}
	var claims jwtClaims
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		return uuid.Nil, ErrInvalidToken
	}

	nowUnix := now.UTC().Unix()
	if claims.Iss != jwtIssuer || claims.Iat <= 0 || claims.Nbf <= 0 || claims.Exp <= claims.Nbf || nowUnix < claims.Nbf || nowUnix >= claims.Exp {
		return uuid.Nil, ErrInvalidToken
	}

	subID, err := uuid.Parse(claims.Sub)
	if err != nil || subID.Version() != 7 || subID.Variant() != uuid.RFC4122 {
		return uuid.Nil, ErrInvalidToken
	}
	return subID, nil
}
