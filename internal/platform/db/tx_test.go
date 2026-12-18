package db_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

func openTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	cfg, err := config.LoadDatabase()
	if err != nil {
		t.Fatalf("LoadDatabase: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)

	pool, err := db.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	return pool, ctx
}

func TestWithTxCommitAndRollback(t *testing.T) {
	pool, ctx := openTestPool(t)

	if _, err := db.Migrate(ctx, pool, nil); err != nil {
		t.Fatalf("bootstrap schema: %v", err)
	}
	probeTable := fmt.Sprintf("magatzem._test_tx_probe_%d", time.Now().UnixNano())
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s (val int NOT NULL)`, probeTable)); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, fmt.Sprintf(`DROP TABLE IF EXISTS %s`, probeTable))
	})

	// 1. Error inside WithTx rolls back prior writes.
	sentinel := errors.New("force rollback")
	err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (val) VALUES (10)`, probeTable)); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("got %v, want %v", err, sentinel)
	}

	// 2. Panic inside WithTx rolls back prior writes and re-panics.
	var panicked any
	func() {
		defer func() {
			panicked = recover()
		}()
		_ = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (val) VALUES (20)`, probeTable)); err != nil {
				return err
			}
			panic("boom tx")
		})
	}()
	if panicked != "boom tx" {
		t.Fatalf("expected re-panic, got %v", panicked)
	}

	// 3. Canceled caller ctx inside WithTx still rolls back cleanly via WithoutCancel.
	reqCtx, cancelReq := context.WithCancel(ctx)
	err = db.WithTx(reqCtx, pool, func(txCtx context.Context, tx db.DBTX) error {
		if _, err := tx.Exec(txCtx, fmt.Sprintf(`INSERT INTO %s (val) VALUES (30)`, probeTable)); err != nil {
			return err
		}
		cancelReq()
		return errors.New("after cancel")
	})
	if err == nil {
		t.Fatal("expected error after canceled context")
	}

	var count int
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s`, probeTable)).Scan(&count); err != nil {
		t.Fatalf("count probe rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("rolled back row count = %d, want 0", count)
	}

	// 4. Successful WithTx commits visibly across transactions.
	err = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		_, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (val) VALUES (42)`, probeTable))
		return err
	})
	if err != nil {
		t.Fatalf("WithTx commit failed: %v", err)
	}
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE val = 42`, probeTable)).Scan(&count); err != nil {
		t.Fatalf("count committed rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("committed row count = %d, want 1", count)
	}
}

func TestNewPoolRedactsPasswordOnInvalidURL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := db.NewPool(ctx, "postgres://magatzem:super-secret-pg-pass@127.0.0.1:notaport/db", 5, 1)
	if err == nil {
		t.Fatal("expected parse error for invalid port")
	}
	if strings.Contains(err.Error(), "super-secret-pg-pass") {
		t.Fatalf("password leaked in NewPool error: %v", err)
	}
}

func TestWithRepeatableReadTxIsolation(t *testing.T) {
	pool, ctx := openTestPool(t)

	err := db.WithRepeatableReadTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		var isoLevel, readOnly string
		if err := tx.QueryRow(ctx, `SHOW transaction_isolation`).Scan(&isoLevel); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SHOW transaction_read_only`).Scan(&readOnly); err != nil {
			return err
		}
		if isoLevel != "repeatable read" {
			t.Fatalf("transaction_isolation = %q, want repeatable read", isoLevel)
		}
		if readOnly != "on" {
			t.Fatalf("transaction_read_only = %q, want on", readOnly)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithRepeatableReadTx failed: %v", err)
	}
}

func TestMigrateIdempotencyAndChecksumDrift(t *testing.T) {
	pool, ctx := openTestPool(t)

	const testVersion = "_test_0000_noop.sql"
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_, _ = pool.Exec(cleanCtx, `DELETE FROM magatzem.schema_migrations WHERE version = $1`, testVersion)
	})

	crlfFS := fstest.MapFS{
		testVersion: {Data: []byte("SELECT 1;\r\n")},
	}
	lfFS := fstest.MapFS{
		testVersion: {Data: []byte("SELECT 1;\n")},
	}

	applied, err := db.Migrate(ctx, pool, crlfFS)
	if err != nil {
		t.Fatalf("first Migrate failed: %v", err)
	}
	if len(applied) != 1 || applied[0] != testVersion {
		t.Fatalf("first Migrate applied = %v, want [%s]", applied, testVersion)
	}

	appliedAgain, err := db.Migrate(ctx, pool, lfFS)
	if err != nil {
		t.Fatalf("second Migrate (CRLF vs LF) failed: %v", err)
	}
	if len(appliedAgain) != 0 {
		t.Fatalf("second Migrate applied = %v, want empty", appliedAgain)
	}

	driftedFS := fstest.MapFS{
		testVersion: {Data: []byte("SELECT 2;\n")},
	}
	_, err = db.Migrate(ctx, pool, driftedFS)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got: %v", err)
	}
}
