package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const migrationLockID = "magatzem.schema_migrations"

// Migrate applies *.sql files from fsys in lexicographical order inside magatzem.schema_migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]string, error) {
	if pool == nil {
		return nil, errors.New("database pool is nil")
	}

	if err := ensureMigrationsTable(ctx, pool); err != nil {
		return nil, err
	}
	if fsys == nil {
		return nil, nil
	}

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations directory: %w", err)
	}

	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			files = append(files, entry.Name())
		}
	}
	sort.Strings(files)

	var applied []string
	for _, name := range files {
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return applied, fmt.Errorf("read migration %s: %w", name, err)
		}
		// Normalize CRLF -> LF so migration checksums match across Windows and Linux.
		normalized := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		sum := sha256.Sum256(normalized)
		checksum := hex.EncodeToString(sum[:])

		ran, err := applySingleMigration(ctx, pool, name, string(normalized), checksum)
		if err != nil {
			return applied, err
		}
		if ran {
			applied = append(applied, name)
		}
	}
	return applied, nil
}

func ensureMigrationsTable(ctx context.Context, pool *pgxpool.Pool) error {
	return WithTx(ctx, pool, func(ctx context.Context, tx DBTX) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, migrationLockID); err != nil {
			return fmt.Errorf("acquire migration bootstrap lock: %w", err)
		}
		if _, err := tx.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS magatzem`); err != nil {
			return fmt.Errorf("create magatzem schema: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			CREATE TABLE IF NOT EXISTS magatzem.schema_migrations (
				version    text PRIMARY KEY,
				checksum   text NOT NULL,
				applied_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP
			)
		`); err != nil {
			return fmt.Errorf("create schema_migrations table: %w", err)
		}
		return nil
	})
}

func applySingleMigration(ctx context.Context, pool *pgxpool.Pool, version, sqlText, checksum string) (bool, error) {
	var executed bool
	err := WithTx(ctx, pool, func(ctx context.Context, tx DBTX) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, migrationLockID); err != nil {
			return fmt.Errorf("acquire migration lock: %w", err)
		}

		var existing string
		err := tx.QueryRow(ctx, `SELECT checksum FROM magatzem.schema_migrations WHERE version = $1`, version).Scan(&existing)
		switch {
		case err == nil:
			if existing != checksum {
				return fmt.Errorf("migration %s checksum mismatch: applied=%s current=%s", version, existing, checksum)
			}
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("check migration %s: %w", version, err)
		}

		// Zero arguments forces pgx simple protocol, supporting multi-statement SQL and DO blocks.
		if _, err := tx.Exec(ctx, sqlText); err != nil {
			return fmt.Errorf("execute migration %s: %w", version, err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.schema_migrations (version, checksum)
			VALUES ($1, $2)
		`, version, checksum); err != nil {
			return fmt.Errorf("record migration %s: %w", version, err)
		}
		executed = true
		return nil
	})
	return executed, err
}
