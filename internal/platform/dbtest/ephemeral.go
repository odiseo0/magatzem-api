package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

var urlCredsPattern = regexp.MustCompile(`://[^/\s@]+@`)

func redactURLCredentials(s string) string {
	return urlCredsPattern.ReplaceAllString(s, "://[REDACTED]@")
}

// OpenEphemeralDB creates an isolated, migrated PostgreSQL database for tests that commit
// append-only Kardex rows (which cannot be deleted due to immutability triggers), and drops
// the database in t.Cleanup using DROP DATABASE ... WITH (FORCE).
// Source: https://www.postgresql.org/docs/16/sql-dropdatabase.html
func OpenEphemeralDB(t *testing.T, maxConns int32) (*pgxpool.Pool, context.Context) {
	t.Helper()

	cfg, err := config.LoadDatabase()
	if err != nil {
		t.Fatalf("LoadDatabase: %v", err)
	}

	adminBootCtx, cancelAdminBoot := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelAdminBoot()

	adminPool, err := db.NewPool(adminBootCtx, cfg.DatabaseURL, 2, 0)
	if err != nil {
		t.Fatalf("NewPool (admin): %v", err)
	}

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		adminPool.Close()
		t.Fatalf("generate ephemeral db suffix: %v", err)
	}
	dbName := "magatzem_test_" + hex.EncodeToString(suffix[:])
	ident := pgx.Identifier{dbName}.Sanitize()

	createCtx, cancelCreate := context.WithTimeout(context.Background(), 30*time.Second)
	_, err = adminPool.Exec(createCtx, "CREATE DATABASE "+ident)
	cancelCreate()
	if err != nil {
		adminPool.Close()
		t.Fatalf("CREATE DATABASE %s: %v", dbName, err)
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		dropCtx, cancelDrop := context.WithTimeout(context.Background(), 30*time.Second)
		_, _ = adminPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
		cancelDrop()
		adminPool.Close()
		t.Fatalf("ParseConfig for ephemeral db: %s", redactURLCredentials(err.Error()))
	}
	poolCfg.ConnConfig.Database = dbName
	if maxConns <= 0 {
		maxConns = 10
	}
	poolCfg.MaxConns = maxConns
	poolCfg.MinConns = 0

	testBootCtx, cancelTestBoot := context.WithTimeout(context.Background(), 30*time.Second)
	testPool, err := pgxpool.NewWithConfig(testBootCtx, poolCfg)
	if err == nil {
		err = testPool.Ping(testBootCtx)
	}
	cancelTestBoot()
	if err != nil {
		if testPool != nil {
			testPool.Close()
		}
		dropCtx, cancelDrop := context.WithTimeout(context.Background(), 30*time.Second)
		_, _ = adminPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
		cancelDrop()
		adminPool.Close()
		t.Fatalf("open ephemeral db %s: %s", dbName, redactURLCredentials(err.Error()))
	}

	t.Cleanup(func() {
		testPool.Close()
		dropCtx, cancelDrop := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelDrop()
		if _, dropErr := adminPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); dropErr != nil {
			t.Errorf("DROP DATABASE %s: %v", dbName, dropErr)
		}
		adminPool.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	t.Cleanup(cancel)

	if _, err := db.Migrate(ctx, testPool, migrations.FS); err != nil {
		t.Fatalf("Migrate ephemeral db %s: %v", dbName, fmt.Errorf("%w", err))
	}
	return testPool, ctx
}
