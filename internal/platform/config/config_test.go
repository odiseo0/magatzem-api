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
		"DATABASE_URL", "HTTP_ADDR", "JWT_SECRET", "ACCESS_TOKEN_TTL", "REFRESH_TOKEN_TTL",
		"LOG_LEVEL", "HTTP_READ_HEADER_TIMEOUT", "HTTP_READ_TIMEOUT", "HTTP_WRITE_TIMEOUT",
		"HTTP_IDLE_TIMEOUT", "HTTP_SHUTDOWN_TIMEOUT", "DB_MAX_CONNS", "DB_MIN_CONNS",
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
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Fatalf("HTTPAddr = %q, want :8080", cfg.HTTPAddr)
	}
	if cfg.AccessTokenTTL != 15*time.Minute {
		t.Fatalf("AccessTokenTTL = %v, want 15m", cfg.AccessTokenTTL)
	}
	if cfg.RefreshTokenTTL != 720*time.Hour {
		t.Fatalf("RefreshTokenTTL = %v, want 720h", cfg.RefreshTokenTTL)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("LogLevel = %v, want INFO", cfg.LogLevel)
	}
	if cfg.DBMaxConns != 10 || cfg.DBMinConns != 1 {
		t.Fatalf("pool = (%d,%d), want (10,1)", cfg.DBMaxConns, cfg.DBMinConns)
	}
}

func TestLoadOverridesAndDotEnvPrecedence(t *testing.T) {
	dir := setIsolatedWorkdir(t)
	clearConfigEnv(t)

	dotEnv := strings.Join([]string{
		"# comment",
		`DATABASE_URL="postgres://dotenv:dotenvpass@localhost:5432/db"`,
		`JWT_SECRET='dotenv-secret-0123456789'`,
		`HTTP_ADDR=":9090"`,
		`LOG_LEVEL=debug`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(dotEnv), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	// Process env must win over .env.
	t.Setenv("HTTP_ADDR", "127.0.0.1:8181")
	t.Setenv("DB_MAX_CONNS", "20")
	t.Setenv("DB_MIN_CONNS", "2")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.DatabaseURL != "postgres://dotenv:dotenvpass@localhost:5432/db" {
		t.Fatalf("unexpected DatabaseURL: %q", cfg.DatabaseURL)
	}
	if cfg.HTTPAddr != "127.0.0.1:8181" {
		t.Fatalf("HTTPAddr = %q, want process env override", cfg.HTTPAddr)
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
	t.Setenv("JWT_SECRET", "short-secret")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), "short-secret") {
		t.Fatalf("expected error without leaking secret, got: %v", err)
	}

	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("HTTP_READ_TIMEOUT", "-5s")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for negative duration")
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
	if strings.Contains(logged, "secret-db-pass") || strings.Contains(logged, "0123456789abcdef") {
		t.Fatalf("secrets leaked in slog output: %s", logged)
	}
	if strings.Contains(cfg.String(), "secret-db-pass") || strings.Contains(cfg.String(), "0123456789abcdef") {
		t.Fatalf("secrets leaked in String(): %s", cfg.String())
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

	dotEnv := "\uFEFFDATABASE_URL=postgres://bom:secret@localhost:5432/bomdb\nJWT_SECRET=bom-secret-0123456789\n"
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
	if _, ok := os.LookupEnv("JWT_SECRET"); ok {
		t.Fatal("Load() mutated os.Environ for JWT_SECRET")
	}
}
