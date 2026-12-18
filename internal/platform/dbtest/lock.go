package dbtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	schemaAuditLockKey int64 = 774202601
	lockAcquireTimeout       = 120 * time.Second
)

// HoldSharedDBLock acquires a PostgreSQL session-level shared advisory lock for the lifetime of t
// using a dedicated lock-acquisition budget so waiting does not consume the test's operational timeout.
// Registering it after t.Cleanup(pool.Close) and before row-deletion cleanups ensures (via LIFO order)
// that seeded rows are deleted before the shared lock is released and before the pool closes.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#ADVISORY-LOCKS
// Source: https://pkg.go.dev/testing#T.Cleanup
func HoldSharedDBLock(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	acquireAdvisoryLock(t, pool, "SELECT pg_advisory_lock_shared($1)", "SELECT pg_advisory_unlock_shared($1)")
}

// HoldExclusiveDBLock acquires a PostgreSQL session-level exclusive advisory lock for the lifetime of t,
// waiting until all parallel tests holding HoldSharedDBLock have finished cleaning up their rows.
func HoldExclusiveDBLock(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	acquireAdvisoryLock(t, pool, "SELECT pg_advisory_lock($1)", "SELECT pg_advisory_unlock($1)")
}

func acquireAdvisoryLock(t *testing.T, pool *pgxpool.Pool, lockSQL, unlockSQL string) {
	t.Helper()
	lockCtx, cancelLock := context.WithTimeout(context.Background(), lockAcquireTimeout)
	defer cancelLock()

	conn, err := pool.Acquire(lockCtx)
	if err != nil {
		t.Fatalf("acquire advisory lock conn: %v", err)
	}
	if _, err := conn.Exec(lockCtx, lockSQL, schemaAuditLockKey); err != nil {
		conn.Release()
		t.Fatalf("exec %s: %v", lockSQL, err)
	}
	t.Cleanup(func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, unlockSQL, schemaAuditLockKey)
		conn.Release()
	})
}
