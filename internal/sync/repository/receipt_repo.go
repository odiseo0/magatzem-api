package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// StoredOperationReceipt holds a persisted sync_operation_receipts row.
type StoredOperationReceipt struct {
	Action       string
	Status       string
	ErrorCode    *string
	ResponseJSON []byte
}

// LockOperationIdempotency acquires a transaction-scoped advisory lock on (workspaceID, operationID)
// using the same key domain as inventory movements to serialize concurrent retries across endpoints.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#ADVISORY-LOCKS
func (r *PostgresRepository) LockOperationIdempotency(
	ctx context.Context,
	q db.DBTX,
	workspaceID, operationID uuid.UUID,
) error {
	_, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mag_op_idem'), hashtext($1::text || ':' || $2::text))`, workspaceID.String(), operationID.String())
	return err
}

// GetOperationReceipt returns an existing receipt from magatzem.sync_operation_receipts.
func (r *PostgresRepository) GetOperationReceipt(
	ctx context.Context,
	q db.DBTX,
	workspaceID, operationID uuid.UUID,
) (StoredOperationReceipt, error) {
	var rec StoredOperationReceipt
	err := q.QueryRow(ctx, `
		SELECT action, status, error_code, response_json
		FROM magatzem.sync_operation_receipts
		WHERE workspace_id = $1 AND operation_id = $2
	`, workspaceID, operationID).Scan(&rec.Action, &rec.Status, &rec.ErrorCode, &rec.ResponseJSON)
	return rec, err
}

// InsertOperationReceipt persists an idempotent operation receipt inside the caller's transaction.
func (r *PostgresRepository) InsertOperationReceipt(
	ctx context.Context,
	q db.DBTX,
	workspaceID, operationID uuid.UUID,
	action, status string,
	errorCode *string,
	responseJSON []byte,
	createdAt time.Time,
) error {
	_, err := q.Exec(ctx, `
		INSERT INTO magatzem.sync_operation_receipts
			(workspace_id, operation_id, action, status, error_code, response_json, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
	`, workspaceID, operationID, action, status, errorCode, string(responseJSON), createdAt)
	return err
}
