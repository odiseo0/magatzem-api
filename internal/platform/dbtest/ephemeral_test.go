package dbtest_test

import (
	"testing"

	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
)

func TestOpenEphemeralDB(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 4)

	var tableCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = 'magatzem' AND table_type = 'BASE TABLE'
	`).Scan(&tableCount); err != nil {
		t.Fatalf("count tables in ephemeral db: %v", err)
	}
	if tableCount != 28 {
		t.Fatalf("ephemeral db table count = %d, want 28", tableCount)
	}
}
