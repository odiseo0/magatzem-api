package config

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const minJWTSecretLen = 16

// DatabaseConfig holds PostgreSQL connection pool configuration.
type DatabaseConfig struct {
	DatabaseURL string
	DBMaxConns  int32
	DBMinConns  int32
}

// LogValue redacts the database URL when logged with slog.
func (c DatabaseConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("database_url", "[REDACTED]"),
		slog.Int("db_max_conns", int(c.DBMaxConns)),
		slog.Int("db_min_conns", int(c.DBMinConns)),
	)
}

// String redacts sensitive credentials.
func (c DatabaseConfig) String() string {
	return fmt.Sprintf("DatabaseConfig{DatabaseURL:[REDACTED] DBMaxConns:%d DBMinConns:%d}", c.DBMaxConns, c.DBMinConns)
}

// Config holds typed runtime settings for the HTTP API server.
type Config struct {
	DatabaseURL           string
	HTTPAddr              string
	JWTSecret             string
	AccessTokenTTL        time.Duration
	RefreshTokenTTL       time.Duration
	LogLevel              slog.Level
	HTTPReadHeaderTimeout time.Duration
	HTTPReadTimeout       time.Duration
	HTTPWriteTimeout      time.Duration
	HTTPIdleTimeout       time.Duration
	HTTPShutdownTimeout   time.Duration
	DBMaxConns            int32
	DBMinConns            int32
}

// LogValue redacts secrets so Config can be passed safely to slog.
// Source: https://pkg.go.dev/log/slog#LogValuer
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("database_url", "[REDACTED]"),
		slog.String("http_addr", c.HTTPAddr),
		slog.String("jwt_secret", "[REDACTED]"),
		slog.Duration("access_token_ttl", c.AccessTokenTTL),
		slog.Duration("refresh_token_ttl", c.RefreshTokenTTL),
		slog.String("log_level", c.LogLevel.String()),
		slog.Duration("http_read_header_timeout", c.HTTPReadHeaderTimeout),
		slog.Duration("http_read_timeout", c.HTTPReadTimeout),
		slog.Duration("http_write_timeout", c.HTTPWriteTimeout),
		slog.Duration("http_idle_timeout", c.HTTPIdleTimeout),
		slog.Duration("http_shutdown_timeout", c.HTTPShutdownTimeout),
		slog.Int("db_max_conns", int(c.DBMaxConns)),
		slog.Int("db_min_conns", int(c.DBMinConns)),
	)
}

// String redacts sensitive credentials.
func (c Config) String() string {
	return fmt.Sprintf("Config{HTTPAddr:%s LogLevel:%s DatabaseURL:[REDACTED] JWTSecret:[REDACTED]}", c.HTTPAddr, c.LogLevel.String())
}

type envLookup func(key string) (string, bool)

// LoadDatabase loads and validates PostgreSQL settings (used by migrator and DB tests).
func LoadDatabase() (DatabaseConfig, error) {
	lookup, err := newEnvLookup()
	if err != nil {
		return DatabaseConfig{}, err
	}
	return loadDatabaseFromEnv(lookup)
}

// Load loads and validates all runtime configuration for cmd/api.
func Load() (Config, error) {
	lookup, err := newEnvLookup()
	if err != nil {
		return Config{}, err
	}

	dbCfg, err := loadDatabaseFromEnv(lookup)
	if err != nil {
		return Config{}, err
	}

	jwtSecret := ""
	if v, ok := lookup("JWT_SECRET"); ok {
		jwtSecret = strings.TrimSpace(v)
	}
	if jwtSecret == "" {
		return Config{}, errors.New("JWT_SECRET is required")
	}
	if len(jwtSecret) < minJWTSecretLen {
		return Config{}, fmt.Errorf("JWT_SECRET must be at least %d bytes", minJWTSecretLen)
	}

	httpAddr := ":8080"
	if v, ok := lookup("HTTP_ADDR"); ok && strings.TrimSpace(v) != "" {
		httpAddr = strings.TrimSpace(v)
	}

	accessTTL, err := parseDurationEnv(lookup, "ACCESS_TOKEN_TTL", 15*time.Minute)
	if err != nil {
		return Config{}, err
	}
	refreshTTL, err := parseDurationEnv(lookup, "REFRESH_TOKEN_TTL", 720*time.Hour)
	if err != nil {
		return Config{}, err
	}
	readHeaderTimeout, err := parseDurationEnv(lookup, "HTTP_READ_HEADER_TIMEOUT", 5*time.Second)
	if err != nil {
		return Config{}, err
	}
	readTimeout, err := parseDurationEnv(lookup, "HTTP_READ_TIMEOUT", 15*time.Second)
	if err != nil {
		return Config{}, err
	}
	writeTimeout, err := parseDurationEnv(lookup, "HTTP_WRITE_TIMEOUT", 30*time.Second)
	if err != nil {
		return Config{}, err
	}
	idleTimeout, err := parseDurationEnv(lookup, "HTTP_IDLE_TIMEOUT", 120*time.Second)
	if err != nil {
		return Config{}, err
	}
	shutdownTimeout, err := parseDurationEnv(lookup, "HTTP_SHUTDOWN_TIMEOUT", 15*time.Second)
	if err != nil {
		return Config{}, err
	}

	logLevel, err := parseLogLevelEnv(lookup, "LOG_LEVEL", slog.LevelInfo)
	if err != nil {
		return Config{}, err
	}

	return Config{
		DatabaseURL:           dbCfg.DatabaseURL,
		HTTPAddr:              httpAddr,
		JWTSecret:             jwtSecret,
		AccessTokenTTL:        accessTTL,
		RefreshTokenTTL:       refreshTTL,
		LogLevel:              logLevel,
		HTTPReadHeaderTimeout: readHeaderTimeout,
		HTTPReadTimeout:       readTimeout,
		HTTPWriteTimeout:      writeTimeout,
		HTTPIdleTimeout:       idleTimeout,
		HTTPShutdownTimeout:   shutdownTimeout,
		DBMaxConns:            dbCfg.DBMaxConns,
		DBMinConns:            dbCfg.DBMinConns,
	}, nil
}

func loadDatabaseFromEnv(lookup envLookup) (DatabaseConfig, error) {
	databaseURL := ""
	if v, ok := lookup("DATABASE_URL"); ok {
		databaseURL = strings.TrimSpace(v)
	}
	if databaseURL == "" {
		return DatabaseConfig{}, errors.New("DATABASE_URL is required")
	}

	maxConns, err := parseInt32Env(lookup, "DB_MAX_CONNS", 10)
	if err != nil {
		return DatabaseConfig{}, err
	}
	minConns, err := parseInt32Env(lookup, "DB_MIN_CONNS", 1)
	if err != nil {
		return DatabaseConfig{}, err
	}
	if minConns < 0 {
		return DatabaseConfig{}, errors.New("DB_MIN_CONNS must be >= 0")
	}
	if maxConns < 1 {
		return DatabaseConfig{}, errors.New("DB_MAX_CONNS must be >= 1")
	}
	if maxConns < minConns {
		return DatabaseConfig{}, errors.New("DB_MAX_CONNS must be >= DB_MIN_CONNS")
	}

	return DatabaseConfig{
		DatabaseURL: databaseURL,
		DBMaxConns:  maxConns,
		DBMinConns:  minConns,
	}, nil
}

func parseDurationEnv(lookup envLookup, key string, fallback time.Duration) (time.Duration, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid duration", key)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be > 0", key)
	}
	return d, nil
}

func parseInt32Env(lookup envLookup, key string, fallback int32) (int32, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid 32-bit integer", key)
	}
	return int32(n), nil
}

func parseLogLevelEnv(lookup envLookup, key string, fallback slog.Level) (slog.Level, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("%s must be one of debug, info, warn, error", key)
	}
}

func newEnvLookup() (envLookup, error) {
	dotEnv, err := readDotEnv()
	if err != nil {
		return nil, err
	}
	return func(key string) (string, bool) {
		if v, ok := os.LookupEnv(key); ok {
			return v, true
		}
		v, ok := dotEnv[key]
		return v, ok
	}, nil
}

// readDotEnv walks up from cwd (stopping at go.mod) to parse an optional .env file
// into an isolated map without mutating os.Environ.
func readDotEnv() (map[string]string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, nil
	}
	envPath := findDotEnv(cwd)
	if envPath == "" {
		return nil, nil
	}
	return parseDotEnvFile(envPath)
}

func findDotEnv(startDir string) string {
	dir := filepath.Clean(startDir)
	for {
		candidate := filepath.Join(dir, ".env")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func parseDotEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open .env: %w", err)
	}
	defer f.Close()

	values := make(map[string]string)
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := scanner.Text()
		if lineNo == 1 {
			line = strings.TrimPrefix(line, "\uFEFF")
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("invalid .env entry on line %d", lineNo)
		}
		key := strings.TrimSpace(k)
		if key == "" {
			return nil, fmt.Errorf("empty .env key on line %d", lineNo)
		}
		val := strings.TrimSpace(v)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, seen := values[key]; !seen {
			values[key] = val
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan .env: %w", err)
	}
	return values, nil
}
