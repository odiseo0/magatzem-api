package config

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setIsolatedWorkdir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// Create a go.mod sentinel so loadDotEnv stops inside this temp dir and never walks into the repo .env.
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/test\n"), 0o600); err != nil {
		t.Fatalf("write sentinel go.mod: %v", err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})
	return dir
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"DATABASE_URL", "HTTP_ADDR",
		"AUTHENTIK_ISSUER_URL", "AUTHENTIK_AUDIENCE", "AUTHENTIK_CLIENT_ID", "AUTHENTIK_JWKS_URL", "AUTHENTIK_USERINFO_URL",
		"AUTHENTIK_JWKS_CACHE_TTL", "AUTHENTIK_CLOCK_SKEW", "AUTHENTIK_HTTP_TIMEOUT",
		"LOG_LEVEL", "HTTP_READ_HEADER_TIMEOUT", "HTTP_READ_TIMEOUT", "HTTP_WRITE_TIMEOUT",
		"HTTP_IDLE_TIMEOUT", "HTTP_SHUTDOWN_TIMEOUT", "DB_MAX_CONNS", "DB_MIN_CONNS",
		"GARAGE_ENDPOINT", "GARAGE_REGION", "GARAGE_BUCKET", "GARAGE_ACCESS_KEY_ID",
		"GARAGE_SECRET_ACCESS_KEY", "GARAGE_USE_PATH_STYLE",
		"GARAGE_PRESIGN_UPLOAD_TTL", "GARAGE_PRESIGN_DOWNLOAD_TTL",
		"GOTENBERG_URL", "GOTENBERG_TIMEOUT", "GOTENBERG_MAX_CONCURRENCY",
		"GOTENBERG_BASIC_AUTH_USER", "GOTENBERG_BASIC_AUTH_PASSWORD",
	}
	for _, k := range keys {
		prev, had := os.LookupEnv(k)
		_ = os.Unsetenv(k)
		key, oldVal, existed := k, prev, had
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(key, oldVal)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func TestLoadDefaults(t *testing.T) {
	setIsolatedWorkdir(t)
	clearConfigEnv(t)

	t.Setenv("DATABASE_URL", "postgres://user:supersecret@localhost:5432/magatzem")
	t.Setenv("AUTHENTIK_ISSUER_URL", "https://auth.example.com/application/o/magatzem/")
	t.Setenv("AUTHENTIK_AUDIENCE", "magatzem-client")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Fatalf("HTTPAddr = %q, want :8080", cfg.HTTPAddr)
	}
	if cfg.AuthentikIssuerURL != "https://auth.example.com/application/o/magatzem/" {
		t.Fatalf("AuthentikIssuerURL = %q", cfg.AuthentikIssuerURL)
	}
	if cfg.AuthentikAudience != "magatzem-client" {
		t.Fatalf("AuthentikAudience = %q", cfg.AuthentikAudience)
	}
	if cfg.AuthentikClientID != "magatzem-client" {
		t.Fatalf("AuthentikClientID = %q, want fallback to AuthentikAudience", cfg.AuthentikClientID)
	}
	if cfg.AuthentikJWKSCacheTTL != 15*time.Minute {
		t.Fatalf("AuthentikJWKSCacheTTL = %v, want 15m", cfg.AuthentikJWKSCacheTTL)
	}
	if cfg.AuthentikClockSkew != 30*time.Second {
		t.Fatalf("AuthentikClockSkew = %v, want 30s", cfg.AuthentikClockSkew)
	}
	if cfg.AuthentikHTTPTimeout != 5*time.Second {
		t.Fatalf("AuthentikHTTPTimeout = %v, want 5s", cfg.AuthentikHTTPTimeout)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("LogLevel = %v, want INFO", cfg.LogLevel)
	}
	if cfg.DBMaxConns != 10 || cfg.DBMinConns != 1 {
		t.Fatalf("pool = (%d,%d), want (10,1)", cfg.DBMaxConns, cfg.DBMinConns)
	}
	if cfg.Garage.Enabled {
		t.Fatal("expected Garage.Enabled=false when GARAGE_* vars are unset")
	}
	if !cfg.Garage.UsePathStyle || cfg.Garage.Region != "garage" || cfg.Garage.PresignUploadTTL != 15*time.Minute {
		t.Fatalf("unexpected default Garage config: %+v", cfg.Garage)
	}
	if cfg.Gotenberg.Enabled {
		t.Fatal("expected Gotenberg.Enabled=false when GOTENBERG_URL is unset")
	}
	if cfg.Gotenberg.Timeout != 20*time.Second || cfg.Gotenberg.MaxConcurrency != 3 {
		t.Fatalf("unexpected default Gotenberg config: %+v", cfg.Gotenberg)
	}
}

func TestLoadOverridesAndDotEnvPrecedence(t *testing.T) {
	dir := setIsolatedWorkdir(t)
	clearConfigEnv(t)

	dotEnv := strings.Join([]string{
		"# comment",
		`DATABASE_URL="postgres://dotenv:dotenvpass@localhost:5432/db"`,
		`AUTHENTIK_ISSUER_URL='https://sso.dotenv.test/application/o/app/'`,
		`AUTHENTIK_AUDIENCE='dotenv-aud'`,
		`AUTHENTIK_JWKS_URL='https://sso.dotenv.test/application/o/app/jwks/'`,
		`AUTHENTIK_USERINFO_URL='https://sso.dotenv.test/application/o/userinfo/'`,
		`AUTHENTIK_CLOCK_SKEW=0s`,
		`HTTP_ADDR=":9090"`,
		`LOG_LEVEL=debug`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(dotEnv), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	// Process env must win over .env.
	t.Setenv("HTTP_ADDR", "127.0.0.1:8181")
	t.Setenv("AUTHENTIK_CLIENT_ID", "custom-pkce-client")
	t.Setenv("DB_MAX_CONNS", "20")
	t.Setenv("DB_MIN_CONNS", "2")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.DatabaseURL != "postgres://dotenv:dotenvpass@localhost:5432/db" {
		t.Fatalf("unexpected DatabaseURL: %q", cfg.DatabaseURL)
	}
	if cfg.AuthentikIssuerURL != "https://sso.dotenv.test/application/o/app/" {
		t.Fatalf("unexpected AuthentikIssuerURL: %q", cfg.AuthentikIssuerURL)
	}
	if cfg.AuthentikJWKSURL != "https://sso.dotenv.test/application/o/app/jwks/" {
		t.Fatalf("unexpected AuthentikJWKSURL: %q", cfg.AuthentikJWKSURL)
	}
	if cfg.AuthentikUserInfoURL != "https://sso.dotenv.test/application/o/userinfo/" {
		t.Fatalf("unexpected AuthentikUserInfoURL: %q", cfg.AuthentikUserInfoURL)
	}
	if cfg.AuthentikClockSkew != 0 {
		t.Fatalf("expected 0s clock skew allowed, got %v", cfg.AuthentikClockSkew)
	}
	if cfg.HTTPAddr != "127.0.0.1:8181" {
		t.Fatalf("HTTPAddr = %q, want process env override", cfg.HTTPAddr)
	}
	if cfg.AuthentikClientID != "custom-pkce-client" {
		t.Fatalf("AuthentikClientID = %q, want custom-pkce-client", cfg.AuthentikClientID)
	}
	if cfg.LogLevel != slog.LevelDebug {
		t.Fatalf("LogLevel = %v, want DEBUG", cfg.LogLevel)
	}
	if cfg.DBMaxConns != 20 || cfg.DBMinConns != 2 {
		t.Fatalf("pool = (%d,%d), want (20,2)", cfg.DBMaxConns, cfg.DBMinConns)
	}
}

func TestLoadValidationAndRedaction(t *testing.T) {
	setIsolatedWorkdir(t)
	clearConfigEnv(t)

	if _, err := Load(); err == nil {
		t.Fatal("expected error when DATABASE_URL is missing")
	}

	t.Setenv("DATABASE_URL", "postgres://u:secret-db-pass@localhost:5432/db")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when AUTHENTIK_ISSUER_URL is missing")
	}

	t.Setenv("AUTHENTIK_ISSUER_URL", "ftp://invalid-scheme/app/")
	t.Setenv("AUTHENTIK_AUDIENCE", "aud-1")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid AUTHENTIK_ISSUER_URL scheme")
	}

	t.Setenv("AUTHENTIK_ISSUER_URL", "https://auth.example.com/application/o/magatzem/")
	t.Setenv("AUTHENTIK_AUDIENCE", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when AUTHENTIK_AUDIENCE is empty")
	}

	t.Setenv("AUTHENTIK_AUDIENCE", "magatzem-client")
	t.Setenv("AUTHENTIK_JWKS_URL", "not-a-url")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid AUTHENTIK_JWKS_URL")
	}

	t.Setenv("AUTHENTIK_JWKS_URL", "")
	t.Setenv("AUTHENTIK_USERINFO_URL", "not-a-userinfo-url")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid AUTHENTIK_USERINFO_URL")
	}

	t.Setenv("AUTHENTIK_USERINFO_URL", "")
	t.Setenv("AUTHENTIK_CLOCK_SKEW", "-1s")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for negative AUTHENTIK_CLOCK_SKEW")
	}

	t.Setenv("AUTHENTIK_CLOCK_SKEW", "10s")
	t.Setenv("HTTP_READ_TIMEOUT", "-5s")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for negative HTTP_READ_TIMEOUT")
	}

	t.Setenv("HTTP_READ_TIMEOUT", "10s")
	t.Setenv("LOG_LEVEL", "verbose")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid LOG_LEVEL")
	}

	t.Setenv("LOG_LEVEL", "warn")
	t.Setenv("DB_MIN_CONNS", "5")
	t.Setenv("DB_MAX_CONNS", "2")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when DB_MAX_CONNS < DB_MIN_CONNS")
	}

	t.Setenv("DB_MAX_CONNS", "5")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("loaded config", slog.Any("cfg", cfg))
	logged := buf.String()
	if strings.Contains(logged, "secret-db-pass") {
		t.Fatalf("DatabaseURL leaked in slog output: %s", logged)
	}
	if strings.Contains(cfg.String(), "secret-db-pass") {
		t.Fatalf("DatabaseURL leaked in String(): %s", cfg.String())
	}

	// Partial Garage config fails fast.
	t.Setenv("GARAGE_ENDPOINT", "https://garage.example.com")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when partial GARAGE_* vars are set")
	}
	t.Setenv("GARAGE_BUCKET", "magatzem-media")
	t.Setenv("GARAGE_ACCESS_KEY_ID", "GK_SECRET_ACCESS_KEY_ID")
	t.Setenv("GARAGE_SECRET_ACCESS_KEY", "super-secret-garage-key")
	t.Setenv("GARAGE_USE_PATH_STYLE", "true")
	cfgGarage, err := Load()
	if err != nil {
		t.Fatalf("Load() with Garage config failed: %v", err)
	}
	if !cfgGarage.Garage.Enabled || cfgGarage.Garage.Bucket != "magatzem-media" {
		t.Fatalf("unexpected Garage config: %+v", cfgGarage.Garage)
	}

	var gBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&gBuf, nil)).Info("garage cfg", slog.Any("cfg", cfgGarage))
	gLogged := gBuf.String()
	for _, secret := range []string{"GK_SECRET_ACCESS_KEY_ID", "super-secret-garage-key"} {
		if strings.Contains(gLogged, secret) {
			t.Fatalf("Garage secret %q leaked in slog output: %s", secret, gLogged)
		}
		if strings.Contains(cfgGarage.String(), secret) || strings.Contains(cfgGarage.Garage.String(), secret) {
			t.Fatalf("Garage secret %q leaked in String()", secret)
		}
	}
}

func TestLoadDatabaseFromRepoDotEnv(t *testing.T) {
	// Does not use setIsolatedWorkdir so it reads the repo .env when present.
	dbCfg, err := LoadDatabase()
	if err != nil {
		t.Fatalf("LoadDatabase() failed: %v", err)
	}
	if dbCfg.DatabaseURL == "" {
		t.Fatal("expected non-empty DatabaseURL")
	}
	if strings.Contains(dbCfg.String(), dbCfg.DatabaseURL) {
		t.Fatal("DatabaseConfig.String() leaked DatabaseURL")
	}
}

func TestLoadDotEnvBOMAndNoProcessEnvMutation(t *testing.T) {
	dir := setIsolatedWorkdir(t)
	clearConfigEnv(t)

	dotEnv := "\uFEFFDATABASE_URL=postgres://bom:secret@localhost:5432/bomdb\nAUTHENTIK_ISSUER_URL=https://auth.example.com/application/o/magatzem/\nAUTHENTIK_AUDIENCE=magatzem-client\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(dotEnv), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() with BOM failed: %v", err)
	}
	if cfg.DatabaseURL != "postgres://bom:secret@localhost:5432/bomdb" {
		t.Fatalf("unexpected DatabaseURL: %q", cfg.DatabaseURL)
	}
	if _, ok := os.LookupEnv("DATABASE_URL"); ok {
		t.Fatal("Load() mutated os.Environ for DATABASE_URL")
	}
	if _, ok := os.LookupEnv("AUTHENTIK_ISSUER_URL"); ok {
		t.Fatal("Load() mutated os.Environ for AUTHENTIK_ISSUER_URL")
	}
}

func TestValidateHTTPURLRejectsEmbeddedCredentials(t *testing.T) {
	setIsolatedWorkdir(t)
	clearConfigEnv(t)

	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
	t.Setenv("AUTHENTIK_ISSUER_URL", "https://user:secret@auth.example.com/application/o/magatzem/")
	t.Setenv("AUTHENTIK_AUDIENCE", "magatzem-client")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for AUTHENTIK_ISSUER_URL with embedded userinfo")
	}

	t.Setenv("AUTHENTIK_ISSUER_URL", "https://auth.example.com/application/o/magatzem/")
	t.Setenv("AUTHENTIK_JWKS_URL", "https://user:secret@auth.example.com/jwks/")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for AUTHENTIK_JWKS_URL with embedded userinfo")
	}
	t.Setenv("AUTHENTIK_JWKS_URL", "")

	t.Setenv("GARAGE_ENDPOINT", "https://gk:secret@garage.example.com")
	t.Setenv("GARAGE_BUCKET", "magatzem-media")
	t.Setenv("GARAGE_ACCESS_KEY_ID", "GK_TEST")
	t.Setenv("GARAGE_SECRET_ACCESS_KEY", "GS_TEST")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for GARAGE_ENDPOINT with embedded userinfo")
	}
}

func TestLoadGotenbergValidationAndRedaction(t *testing.T) {
	setIsolatedWorkdir(t)
	clearConfigEnv(t)

	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
	t.Setenv("AUTHENTIK_ISSUER_URL", "https://auth.example.com/application/o/magatzem/")
	t.Setenv("AUTHENTIK_AUDIENCE", "magatzem-client")

	// Reject embedded credentials in GOTENBERG_URL.
	t.Setenv("GOTENBERG_URL", "http://user:pass@gotenberg:3000")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for GOTENBERG_URL with embedded credentials")
	}

	// Reject mismatched basic auth user/password pair.
	t.Setenv("GOTENBERG_URL", "http://gotenberg:3000")
	t.Setenv("GOTENBERG_BASIC_AUTH_USER", "got-user")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when GOTENBERG_BASIC_AUTH_PASSWORD is missing")
	}

	t.Setenv("GOTENBERG_BASIC_AUTH_PASSWORD", "SUPER_SECRET_GOTENBERG_PASS")
	t.Setenv("GOTENBERG_TIMEOUT", "18s")
	t.Setenv("GOTENBERG_MAX_CONCURRENCY", "4")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() with valid Gotenberg config failed: %v", err)
	}
	if !cfg.Gotenberg.Enabled || cfg.Gotenberg.URL != "http://gotenberg:3000" || cfg.Gotenberg.Timeout != 18*time.Second || cfg.Gotenberg.MaxConcurrency != 4 {
		t.Fatalf("unexpected Gotenberg config: %+v", cfg.Gotenberg)
	}

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("cfg", slog.Any("cfg", cfg))
	logged := buf.String()
	for _, secret := range []string{"got-user", "SUPER_SECRET_GOTENBERG_PASS"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("Gotenberg secret %q leaked in slog: %s", secret, logged)
		}
		if strings.Contains(cfg.String(), secret) || strings.Contains(cfg.Gotenberg.String(), secret) {
			t.Fatalf("Gotenberg secret %q leaked in String()", secret)
		}
	}
}
