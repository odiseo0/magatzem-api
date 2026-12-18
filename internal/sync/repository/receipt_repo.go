package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// StoredOperationReceipt holds a persisted sync_operation_receipts row.
type StoredOperationReceipt struct {
	Action                 string
	Status                 string
	ErrorCode              *string
	ResponseJSON           []byte
	ResolvedAt             *time.Time
	ResolutionKind         *string
	ResolutionNote         *string
	ResolvedByUserID       *uuid.UUID
	ReplacementOperationID *uuid.UUID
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
		SELECT action, status, error_code, response_json,
		       resolved_at, resolution_kind, resolution_note, resolved_by_user_id, replacement_operation_id
		FROM magatzem.sync_operation_receipts
		WHERE workspace_id = $1 AND operation_id = $2
	`, workspaceID, operationID).Scan(
		&rec.Action, &rec.Status, &rec.ErrorCode, &rec.ResponseJSON,
		&rec.ResolvedAt, &rec.ResolutionKind, &rec.ResolutionNote, &rec.ResolvedByUserID, &rec.ReplacementOperationID,
	)
	return rec, err
}

// GetOperationReceiptForUpdate locks and returns a sync_operation_receipts row within workspaceID.
func (r *PostgresRepository) GetOperationReceiptForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, operationID uuid.UUID,
) (StoredOperationReceipt, error) {
	var rec StoredOperationReceipt
	err := q.QueryRow(ctx, `
		SELECT action, status, error_code, response_json,
		       resolved_at, resolution_kind, resolution_note, resolved_by_user_id, replacement_operation_id
		FROM magatzem.sync_operation_receipts
		WHERE workspace_id = $1 AND operation_id = $2
		FOR UPDATE
	`, workspaceID, operationID).Scan(
		&rec.Action, &rec.Status, &rec.ErrorCode, &rec.ResponseJSON,
		&rec.ResolvedAt, &rec.ResolutionKind, &rec.ResolutionNote, &rec.ResolvedByUserID, &rec.ReplacementOperationID,
	)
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

// ResolveOperationReceipt stamps manual resolution metadata on a conflict/rejected receipt row.
func (r *PostgresRepository) ResolveOperationReceipt(
	ctx context.Context,
	q db.DBTX,
	workspaceID, operationID uuid.UUID,
	resolutionKind string,
	resolutionNote *string,
	resolvedByUserID uuid.UUID,
	replacementOperationID *uuid.UUID,
	resolvedAt time.Time,
) error {
	_, err := q.Exec(ctx, `
		UPDATE magatzem.sync_operation_receipts
		SET resolved_at = $3,
		    resolution_kind = $4,
		    resolution_note = $5,
		    resolved_by_user_id = $6,
		    replacement_operation_id = $7
		WHERE workspace_id = $1 AND operation_id = $2
	`, workspaceID, operationID, resolvedAt, resolutionKind, resolutionNote, resolvedByUserID, replacementOperationID)
	return err
}

// CountUnresolvedConflicts returns the workspace's live count of unresolved conflict/rejected receipts.
func (r *PostgresRepository) CountUnresolvedConflicts(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) (int, error) {
	var cnt int
	err := q.QueryRow(ctx, `
		SELECT COUNT(*)::int
		FROM magatzem.sync_operation_receipts
		WHERE workspace_id = $1
		  AND status IN ('conflict', 'rejected')
		  AND resolved_at IS NULL
	`, workspaceID).Scan(&cnt)
	return cnt, err
}
