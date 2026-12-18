package config

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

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

// GarageConfig holds optional Garage S3 object-storage settings.
// When Enabled is false in local development, /v1/media/* returns a controlled 503 error.
type GarageConfig struct {
	Enabled            bool
	Endpoint           string
	Region             string
	Bucket             string
	AccessKeyID        string
	SecretAccessKey    string
	UsePathStyle       bool
	PresignUploadTTL   time.Duration
	PresignDownloadTTL time.Duration
}

// LogValue redacts Garage S3 credentials when logged with slog.
func (c GarageConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Bool("enabled", c.Enabled),
		slog.String("endpoint", c.Endpoint),
		slog.String("region", c.Region),
		slog.String("bucket", c.Bucket),
		slog.String("access_key_id", redactIfSet(c.AccessKeyID)),
		slog.String("secret_access_key", redactIfSet(c.SecretAccessKey)),
		slog.Bool("use_path_style", c.UsePathStyle),
		slog.Duration("presign_upload_ttl", c.PresignUploadTTL),
		slog.Duration("presign_download_ttl", c.PresignDownloadTTL),
	)
}

// String redacts Garage S3 credentials.
func (c GarageConfig) String() string {
	return fmt.Sprintf("GarageConfig{Enabled:%t Endpoint:%s Region:%s Bucket:%s AccessKeyID:%s SecretAccessKey:%s UsePathStyle:%t}",
		c.Enabled, c.Endpoint, c.Region, c.Bucket, redactIfSet(c.AccessKeyID), redactIfSet(c.SecretAccessKey), c.UsePathStyle)
}

// GotenbergConfig holds optional Gotenberg v8 PDF renderer settings.
// When Enabled is false in local development, PDF endpoints return a controlled 503 error.
type GotenbergConfig struct {
	Enabled           bool
	URL               string
	Timeout           time.Duration
	MaxConcurrency    int
	BasicAuthUser     string
	BasicAuthPassword string
}

// LogValue redacts Gotenberg Basic Auth credentials when logged with slog.
func (c GotenbergConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Bool("enabled", c.Enabled),
		slog.String("url", c.URL),
		slog.Duration("timeout", c.Timeout),
		slog.Int("max_concurrency", c.MaxConcurrency),
		slog.String("basic_auth_user", redactIfSet(c.BasicAuthUser)),
		slog.String("basic_auth_password", redactIfSet(c.BasicAuthPassword)),
	)
}

// String redacts Gotenberg Basic Auth credentials.
func (c GotenbergConfig) String() string {
	return fmt.Sprintf("GotenbergConfig{Enabled:%t URL:%s Timeout:%s MaxConcurrency:%d BasicAuthUser:%s BasicAuthPassword:%s}",
		c.Enabled, c.URL, c.Timeout, c.MaxConcurrency, redactIfSet(c.BasicAuthUser), redactIfSet(c.BasicAuthPassword))
}

func redactIfSet(v string) string {
	if v == "" {
		return ""
	}
	return "[REDACTED]"
}

// Config holds typed runtime settings for the HTTP API server.
type Config struct {
	DatabaseURL           string
	HTTPAddr              string
	AuthentikIssuerURL    string
	AuthentikAudience     string
	AuthentikClientID     string
	AuthentikJWKSURL      string
	AuthentikUserInfoURL  string
	AuthentikJWKSCacheTTL time.Duration
	AuthentikClockSkew    time.Duration
	AuthentikHTTPTimeout  time.Duration
	Garage                GarageConfig
	Gotenberg             GotenbergConfig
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
		slog.String("authentik_issuer_url", c.AuthentikIssuerURL),
		slog.String("authentik_audience", c.AuthentikAudience),
		slog.String("authentik_client_id", c.AuthentikClientID),
		slog.String("authentik_jwks_url", c.AuthentikJWKSURL),
		slog.String("authentik_userinfo_url", c.AuthentikUserInfoURL),
		slog.Duration("authentik_jwks_cache_ttl", c.AuthentikJWKSCacheTTL),
		slog.Duration("authentik_clock_skew", c.AuthentikClockSkew),
		slog.Duration("authentik_http_timeout", c.AuthentikHTTPTimeout),
		slog.Any("garage", c.Garage),
		slog.Any("gotenberg", c.Gotenberg),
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
	return fmt.Sprintf("Config{HTTPAddr:%s LogLevel:%s AuthentikIssuerURL:%s AuthentikAudience:%s AuthentikClientID:%s Garage:%s Gotenberg:%s DatabaseURL:[REDACTED]}",
		c.HTTPAddr, c.LogLevel.String(), c.AuthentikIssuerURL, c.AuthentikAudience, c.AuthentikClientID, c.Garage.String(), c.Gotenberg.String())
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

	authentikIssuerURL := ""
	if v, ok := lookup("AUTHENTIK_ISSUER_URL"); ok {
		authentikIssuerURL = strings.TrimSpace(v)
	}
	if authentikIssuerURL == "" {
		return Config{}, errors.New("AUTHENTIK_ISSUER_URL is required")
	}
	if err := validateHTTPURL("AUTHENTIK_ISSUER_URL", authentikIssuerURL); err != nil {
		return Config{}, err
	}

	authentikAudience := ""
	if v, ok := lookup("AUTHENTIK_AUDIENCE"); ok {
		authentikAudience = strings.TrimSpace(v)
	}
	if authentikAudience == "" {
		return Config{}, errors.New("AUTHENTIK_AUDIENCE is required")
	}

	authentikClientID := authentikAudience
	if v, ok := lookup("AUTHENTIK_CLIENT_ID"); ok && strings.TrimSpace(v) != "" {
		authentikClientID = strings.TrimSpace(v)
	}

	authentikJWKSURL := ""
	if v, ok := lookup("AUTHENTIK_JWKS_URL"); ok && strings.TrimSpace(v) != "" {
		authentikJWKSURL = strings.TrimSpace(v)
		if err := validateHTTPURL("AUTHENTIK_JWKS_URL", authentikJWKSURL); err != nil {
			return Config{}, err
		}
	}

	authentikUserInfoURL := ""
	if v, ok := lookup("AUTHENTIK_USERINFO_URL"); ok && strings.TrimSpace(v) != "" {
		authentikUserInfoURL = strings.TrimSpace(v)
		if err := validateHTTPURL("AUTHENTIK_USERINFO_URL", authentikUserInfoURL); err != nil {
			return Config{}, err
		}
	}

	httpAddr := ":8080"
	if v, ok := lookup("HTTP_ADDR"); ok && strings.TrimSpace(v) != "" {
		httpAddr = strings.TrimSpace(v)
	}

	jwksCacheTTL, err := parseDurationEnv(lookup, "AUTHENTIK_JWKS_CACHE_TTL", 15*time.Minute)
	if err != nil {
		return Config{}, err
	}
	clockSkew, err := parseNonNegativeDurationEnv(lookup, "AUTHENTIK_CLOCK_SKEW", 30*time.Second)
	if err != nil {
		return Config{}, err
	}
	authentikHTTPTimeout, err := parseDurationEnv(lookup, "AUTHENTIK_HTTP_TIMEOUT", 5*time.Second)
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

	garageCfg, err := loadGarageFromEnv(lookup)
	if err != nil {
		return Config{}, err
	}

	gotenbergCfg, err := loadGotenbergFromEnv(lookup)
	if err != nil {
		return Config{}, err
	}

	return Config{
		DatabaseURL:           dbCfg.DatabaseURL,
		HTTPAddr:              httpAddr,
		AuthentikIssuerURL:    authentikIssuerURL,
		AuthentikAudience:     authentikAudience,
		AuthentikClientID:     authentikClientID,
		AuthentikJWKSURL:      authentikJWKSURL,
		AuthentikUserInfoURL:  authentikUserInfoURL,
		AuthentikJWKSCacheTTL: jwksCacheTTL,
		AuthentikClockSkew:    clockSkew,
		AuthentikHTTPTimeout:  authentikHTTPTimeout,
		Garage:                garageCfg,
		Gotenberg:             gotenbergCfg,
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

func trimEnv(lookup envLookup, key string) string {
	if v, ok := lookup(key); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func loadGarageFromEnv(lookup envLookup) (GarageConfig, error) {
	endpoint := trimEnv(lookup, "GARAGE_ENDPOINT")
	region := trimEnv(lookup, "GARAGE_REGION")
	if region == "" {
		region = "garage"
	}
	bucket := trimEnv(lookup, "GARAGE_BUCKET")
	accessKey := trimEnv(lookup, "GARAGE_ACCESS_KEY_ID")
	secretKey := trimEnv(lookup, "GARAGE_SECRET_ACCESS_KEY")

	usePathStyle, err := parseBoolEnv(lookup, "GARAGE_USE_PATH_STYLE", true)
	if err != nil {
		return GarageConfig{}, err
	}
	uploadTTL, err := parseDurationEnv(lookup, "GARAGE_PRESIGN_UPLOAD_TTL", 15*time.Minute)
	if err != nil {
		return GarageConfig{}, err
	}
	downloadTTL, err := parseDurationEnv(lookup, "GARAGE_PRESIGN_DOWNLOAD_TTL", 15*time.Minute)
	if err != nil {
		return GarageConfig{}, err
	}

	anySet := endpoint != "" || bucket != "" || accessKey != "" || secretKey != ""
	if !anySet {
		return GarageConfig{
			Enabled:            false,
			Region:             region,
			UsePathStyle:       usePathStyle,
			PresignUploadTTL:   uploadTTL,
			PresignDownloadTTL: downloadTTL,
		}, nil
	}

	if endpoint == "" {
		return GarageConfig{}, errors.New("GARAGE_ENDPOINT is required when Garage is configured")
	}
	if err := validateHTTPURL("GARAGE_ENDPOINT", endpoint); err != nil {
		return GarageConfig{}, err
	}
	if bucket == "" {
		return GarageConfig{}, errors.New("GARAGE_BUCKET is required when Garage is configured")
	}
	if accessKey == "" {
		return GarageConfig{}, errors.New("GARAGE_ACCESS_KEY_ID is required when Garage is configured")
	}
	if secretKey == "" {
		return GarageConfig{}, errors.New("GARAGE_SECRET_ACCESS_KEY is required when Garage is configured")
	}

	return GarageConfig{
		Enabled:            true,
		Endpoint:           strings.TrimRight(endpoint, "/"),
		Region:             region,
		Bucket:             bucket,
		AccessKeyID:        accessKey,
		SecretAccessKey:    secretKey,
		UsePathStyle:       usePathStyle,
		PresignUploadTTL:   uploadTTL,
		PresignDownloadTTL: downloadTTL,
	}, nil
}

func loadGotenbergFromEnv(lookup envLookup) (GotenbergConfig, error) {
	rawURL := trimEnv(lookup, "GOTENBERG_URL")
	timeout, err := parseDurationEnv(lookup, "GOTENBERG_TIMEOUT", 20*time.Second)
	if err != nil {
		return GotenbergConfig{}, err
	}
	maxConc32, err := parseInt32Env(lookup, "GOTENBERG_MAX_CONCURRENCY", 3)
	if err != nil {
		return GotenbergConfig{}, err
	}
	if maxConc32 < 1 || maxConc32 > 32 {
		return GotenbergConfig{}, errors.New("GOTENBERG_MAX_CONCURRENCY must be between 1 and 32")
	}
	authUser := trimEnv(lookup, "GOTENBERG_BASIC_AUTH_USER")
	authPass := trimEnv(lookup, "GOTENBERG_BASIC_AUTH_PASSWORD")
	if (authUser == "") != (authPass == "") {
		return GotenbergConfig{}, errors.New("GOTENBERG_BASIC_AUTH_USER and GOTENBERG_BASIC_AUTH_PASSWORD must both be set")
	}

	if rawURL == "" {
		return GotenbergConfig{
			Enabled:        false,
			Timeout:        timeout,
			MaxConcurrency: int(maxConc32),
		}, nil
	}
	if err := validateHTTPURL("GOTENBERG_URL", rawURL); err != nil {
		return GotenbergConfig{}, err
	}
	return GotenbergConfig{
		Enabled:           true,
		URL:               strings.TrimRight(rawURL, "/"),
		Timeout:           timeout,
		MaxConcurrency:    int(maxConc32),
		BasicAuthUser:     authUser,
		BasicAuthPassword: authPass,
	}, nil
}

func parseBoolEnv(lookup envLookup, key string, fallback bool) (bool, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("%s must be a valid boolean", key)
	}
	return b, nil
}

func validateHTTPURL(key, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be a valid http or https URL", key)
	}
	if u.User != nil {
		return fmt.Errorf("%s must not contain embedded credentials", key)
	}
	return nil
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

func parseNonNegativeDurationEnv(lookup envLookup, key string, fallback time.Duration) (time.Duration, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid duration", key)
	}
	if d < 0 {
		return 0, fmt.Errorf("%s must be >= 0", key)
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
