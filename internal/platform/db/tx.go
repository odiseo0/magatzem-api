package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DBTX exposes query and execution methods shared by *pgxpool.Pool and pgx.Tx
// while intentionally hiding Commit and Rollback from repositories.
type DBTX interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// WithTx executes fn inside a single ReadCommitted transaction managed by application code.
// Source: https://pkg.go.dev/github.com/jackc/pgx/v5/pgxpool#Pool.BeginTx
func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(ctx context.Context, tx DBTX) error) error {
	return runInTx(ctx, pool, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	}, fn)
}

// WithRepeatableReadTx executes fn inside a read-only REPEATABLE READ snapshot transaction.
// Source: https://www.postgresql.org/docs/16/transaction-iso.html
func WithRepeatableReadTx(ctx context.Context, pool *pgxpool.Pool, fn func(ctx context.Context, tx DBTX) error) error {
	return runInTx(ctx, pool, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	}, fn)
}

func runInTx(ctx context.Context, pool *pgxpool.Pool, opts pgx.TxOptions, fn func(ctx context.Context, tx DBTX) error) (err error) {
	if pool == nil {
		return errors.New("database pool is nil")
	}

	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			// Detach cancellation so PostgreSQL receives ROLLBACK even if caller ctx was canceled.
			// Source: https://pkg.go.dev/context#WithoutCancel
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = tx.Rollback(rbCtx)
		}
	}()

	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	committed = true
	return nil
}
