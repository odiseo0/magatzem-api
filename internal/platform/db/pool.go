package db

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	urlCredsPattern      = regexp.MustCompile(`://[^/\s@]+@`)
	libpqPasswordPattern = regexp.MustCompile(`(?i)\bpassword\s*=\s*(?:'[^']*'|[^\s]+)`)
)

func redactURLCredentials(s string) string {
	s = urlCredsPattern.ReplaceAllString(s, "://[REDACTED]@")
	return libpqPasswordPattern.ReplaceAllString(s, "password=[REDACTED]")
}

// NewPool creates a configured pgxpool.Pool and verifies connectivity via Ping.
// Source: https://pkg.go.dev/github.com/jackc/pgx/v5/pgxpool#NewWithConfig
func NewPool(ctx context.Context, databaseURL string, maxConns, minConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database config: %s", redactURLCredentials(err.Error()))
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	if minConns >= 0 {
		cfg.MinConns = minConns
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create database pool: %s", redactURLCredentials(err.Error()))
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %s", redactURLCredentials(err.Error()))
	}
	return pool, nil
}
