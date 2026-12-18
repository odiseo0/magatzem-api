package repository

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// MovementFilter scopes Kardex history queries for an item.
type MovementFilter struct {
	LocationID   *uuid.UUID
	MovementKind *domain.MovementKind
	BatchID      *uuid.UUID
}

const movementColumns = `id, workspace_id, item_id, location_id, target_location_id,
	batch_id, rfid_tag_id, restock_order_id, cycle_count_id, scan_session_id,
	movement_kind, capture_method, qty_delta, qty_before, qty_after,
	unit_cost::text, unit_sale_price::text, currency, reason,
	actor_user_id, integration_token_id, operation_id, occurred_at, created_at`

func scanMovement(s rowScanner) (domain.Movement, error) {
	var m domain.Movement
	err := s.Scan(
		&m.ID,
		&m.WorkspaceID,
		&m.ItemID,
		&m.LocationID,
		&m.TargetLocationID,
		&m.BatchID,
		&m.RFIDTagID,
		&m.RestockOrderID,
		&m.CycleCountID,
		&m.ScanSessionID,
		&m.MovementKind,
		&m.CaptureMethod,
		&m.QtyDelta,
		&m.QtyBefore,
		&m.QtyAfter,
		&m.UnitCost,
		&m.UnitSalePrice,
		&m.Currency,
		&m.Reason,
		&m.ActorUserID,
		&m.IntegrationTokenID,
		&m.OperationID,
		&m.OccurredAt,
		&m.CreatedAt,
	)
	return m, err
}

// RFIDTagBinding carries workspace-scoped RFID tag state and target links.
type RFIDTagBinding struct {
	Status     string
	TargetType string
	ItemID     *uuid.UUID
	BatchID    *uuid.UUID
}

// OperationReceipt stores an idempotent operation result from magatzem.sync_operation_receipts.
type OperationReceipt struct {
	Action       string
	Status       string
	ErrorCode    *string
	ResponseJSON []byte
}

// LockLocationsForShare locks and returns statuses for locationIDs in deterministic ascending UUID order.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
func (r *PostgresRepository) LockLocationsForShare(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	locationIDs []uuid.UUID,
) (map[uuid.UUID]domain.RecordStatus, error) {
	seen := make(map[uuid.UUID]struct{}, len(locationIDs))
	sorted := make([]uuid.UUID, 0, len(locationIDs))
	for _, id := range locationIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	slices.SortFunc(sorted, func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})
	if len(sorted) == 0 {
		return map[uuid.UUID]domain.RecordStatus{}, nil
	}

	rows, err := q.Query(ctx, `
		SELECT id, status
		FROM magatzem.locations
		WHERE workspace_id = $1 AND id = ANY($2::uuid[])
		ORDER BY id ASC
		FOR SHARE
	`, workspaceID, sorted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uuid.UUID]domain.RecordStatus, len(sorted))
	for rows.Next() {
		var id uuid.UUID
		var status domain.RecordStatus
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// LockItemsForShare locks and returns items in deterministic ascending UUID order (FOR SHARE).
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
func (r *PostgresRepository) LockItemsForShare(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	itemIDs []uuid.UUID,
) (map[uuid.UUID]domain.Item, error) {
	seen := make(map[uuid.UUID]struct{}, len(itemIDs))
	sorted := make([]uuid.UUID, 0, len(itemIDs))
	for _, id := range itemIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	slices.SortFunc(sorted, func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})
	if len(sorted) == 0 {
		return map[uuid.UUID]domain.Item{}, nil
	}

	rows, err := q.Query(ctx, `
		SELECT `+itemColumnsPlain+`
		FROM magatzem.items
		WHERE workspace_id = $1 AND id = ANY($2::uuid[])
		ORDER BY id ASC
		FOR SHARE
	`, workspaceID, sorted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uuid.UUID]domain.Item, len(sorted))
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out[it.ID] = it
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetRFIDTagBinding locks and returns RFID tag binding details within workspaceID.
func (r *PostgresRepository) GetRFIDTagBinding(
	ctx context.Context,
	q db.DBTX,
	workspaceID, rfidTagID uuid.UUID,
) (RFIDTagBinding, error) {
	var b RFIDTagBinding
	err := q.QueryRow(ctx, `
		SELECT status, target_type, item_id, batch_id
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1 AND id = $2
		FOR SHARE
	`, workspaceID, rfidTagID).Scan(&b.Status, &b.TargetType, &b.ItemID, &b.BatchID)
	return b, err
}

// LockOperationIdempotency acquires a transaction-scoped advisory lock on (workspaceID, operationID)
// to serialize concurrent retries before reading or inserting sync_operation_receipts.
func (r *PostgresRepository) LockOperationIdempotency(
	ctx context.Context,
	q db.DBTX,
	workspaceID, operationID uuid.UUID,
) error {
	_, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mag_op_idem'), hashtext($1::text || ':' || $2::text))`, workspaceID.String(), operationID.String())
	return err
}

// GetOperationReceipt returns an existing sync_operation_receipts entry for (workspaceID, operationID).
func (r *PostgresRepository) GetOperationReceipt(
	ctx context.Context,
	q db.DBTX,
	workspaceID, operationID uuid.UUID,
) (OperationReceipt, error) {
	var rec OperationReceipt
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

// EnsureAndLockStockBalances materializes missing stock_balances rows and locks all requested
// (item_id, location_id) rows in deterministic ascending UUID order to prevent deadlocks.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
func (r *PostgresRepository) EnsureAndLockStockBalances(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
	locationIDs []uuid.UUID,
	now time.Time,
) (map[uuid.UUID]domain.StockBalance, error) {
	seen := make(map[uuid.UUID]struct{}, len(locationIDs))
	sorted := make([]uuid.UUID, 0, len(locationIDs))
	for _, id := range locationIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	slices.SortFunc(sorted, func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})

	if len(sorted) == 0 {
		return map[uuid.UUID]domain.StockBalance{}, nil
	}

	if _, err := q.Exec(ctx, `
		INSERT INTO magatzem.stock_balances (workspace_id, item_id, location_id, qty_on_hand, updated_at)
		SELECT $1, $2, loc_id, 0, $4
		FROM unnest($3::uuid[]) AS loc_id
		ON CONFLICT (workspace_id, item_id, location_id) DO NOTHING
	`, workspaceID, itemID, sorted, now); err != nil {
		return nil, err
	}

	rows, err := q.Query(ctx, `
		SELECT workspace_id, item_id, location_id, qty_on_hand, updated_at
		FROM magatzem.stock_balances
		WHERE workspace_id = $1 AND item_id = $2 AND location_id = ANY($3::uuid[])
		ORDER BY item_id ASC, location_id ASC
		FOR UPDATE
	`, workspaceID, itemID, sorted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uuid.UUID]domain.StockBalance, len(sorted))
	for rows.Next() {
		var sb domain.StockBalance
		if err := rows.Scan(&sb.WorkspaceID, &sb.ItemID, &sb.LocationID, &sb.QtyOnHand, &sb.UpdatedAt); err != nil {
			return nil, err
		}
		out[sb.LocationID] = sb
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateStockBalance updates a locked stock_balances row.
func (r *PostgresRepository) UpdateStockBalance(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID, locationID uuid.UUID,
	qtyOnHand int,
	now time.Time,
) (domain.StockBalance, error) {
	var sb domain.StockBalance
	err := q.QueryRow(ctx, `
		UPDATE magatzem.stock_balances
		SET qty_on_hand = $4,
		    updated_at = GREATEST(updated_at, $5::timestamptz)
		WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3
		RETURNING workspace_id, item_id, location_id, qty_on_hand, updated_at
	`, workspaceID, itemID, locationID, qtyOnHand, now).Scan(
		&sb.WorkspaceID, &sb.ItemID, &sb.LocationID, &sb.QtyOnHand, &sb.UpdatedAt,
	)
	return sb, err
}

// GetBatchForUpdate locks and returns a batch by ID inside workspaceID.
func (r *PostgresRepository) GetBatchForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, batchID uuid.UUID,
) (domain.Batch, error) {
	row := q.QueryRow(ctx, `
		SELECT `+batchColumns+`
		FROM magatzem.batches
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, batchID)
	return scanBatch(row)
}

// GetBatchByItemLocForUpdate locks and returns a batch scoped to (workspaceID, itemID, locationID, batchID).
func (r *PostgresRepository) GetBatchByItemLocForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID, locationID, batchID uuid.UUID,
) (domain.Batch, error) {
	row := q.QueryRow(ctx, `
		SELECT `+batchColumns+`
		FROM magatzem.batches
		WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3 AND id = $4
		FOR UPDATE
	`, workspaceID, itemID, locationID, batchID)
	return scanBatch(row)
}

// EnsureAndLockBatchByNaturalKey finds or initializes a batch by natural key (item, location, batch_code, expires_at)
// and locks it with FOR UPDATE without failing on concurrent insertion races.
func (r *PostgresRepository) EnsureAndLockBatchByNaturalKey(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID, locationID uuid.UUID,
	batchCode, expiresAt string,
	now time.Time,
) (domain.Batch, bool, error) {
	row := q.QueryRow(ctx, `
		SELECT `+batchColumns+`
		FROM magatzem.batches
		WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3 AND batch_code = $4 AND expires_at = $5::date
		FOR UPDATE
	`, workspaceID, itemID, locationID, batchCode, expiresAt)
	existing, err := scanBatch(row)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.Batch{}, false, err
	}

	newID, err := uuid.NewV7()
	if err != nil {
		return domain.Batch{}, false, fmt.Errorf("generate batch id: %w", err)
	}
	tag, err := q.Exec(ctx, `
		INSERT INTO magatzem.batches (
			id, workspace_id, item_id, location_id, batch_code, expires_at,
			qty_remaining, status, created_at, updated_at, version
		)
		VALUES ($1, $2, $3, $4, $5, $6::date, 0, 'depleted', $7, $7, 1)
		ON CONFLICT (workspace_id, item_id, location_id, batch_code, expires_at) DO NOTHING
	`, newID, workspaceID, itemID, locationID, batchCode, expiresAt, now)
	if err != nil {
		return domain.Batch{}, false, classifyPgError(err)
	}
	inserted := tag.RowsAffected() > 0

	locked, err := scanBatch(q.QueryRow(ctx, `
		SELECT `+batchColumns+`
		FROM magatzem.batches
		WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3 AND batch_code = $4 AND expires_at = $5::date
		FOR UPDATE
	`, workspaceID, itemID, locationID, batchCode, expiresAt))
	return locked, inserted, err
}

// LockEligibleFEFOBatches locks all active non-expired batches with qty_remaining > 0
// in strict FEFO order (expires_at ASC, id ASC).
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
func (r *PostgresRepository) LockEligibleFEFOBatches(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID, locationID uuid.UUID,
	localToday string,
) ([]domain.Batch, error) {
	rows, err := q.Query(ctx, `
		SELECT `+batchColumns+`
		FROM magatzem.batches
		WHERE workspace_id = $1
		  AND item_id = $2
		  AND location_id = $3
		  AND status = 'active'
		  AND qty_remaining > 0
		  AND expires_at >= $4::date
		ORDER BY expires_at ASC, id ASC
		FOR UPDATE
	`, workspaceID, itemID, locationID, localToday)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var batches []domain.Batch
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, err
		}
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return batches, nil
}

// UpdateBatchQuantityAndStatus updates qty_remaining, status, and quarantine_reason on a locked batch.
func (r *PostgresRepository) UpdateBatchQuantityAndStatus(
	ctx context.Context,
	q db.DBTX,
	workspaceID, batchID uuid.UUID,
	qtyRemaining int,
	status domain.BatchStatus,
	quarantineReason *string,
	incrementVersion bool,
	now time.Time,
) (domain.Batch, error) {
	verExpr := "version + 1"
	if !incrementVersion {
		verExpr = "version"
	}
	row := q.QueryRow(ctx, fmt.Sprintf(`
		UPDATE magatzem.batches
		SET qty_remaining = $3,
		    status = $4,
		    quarantine_reason = $5,
		    version = %s,
		    updated_at = GREATEST(updated_at, $6::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+batchColumns, verExpr),
		workspaceID, batchID, qtyRemaining, string(status), quarantineReason, now,
	)
	return scanBatch(row)
}

// UpdateBatchQuarantineStatus transitions quarantine state on a locked batch and increments version.
func (r *PostgresRepository) UpdateBatchQuarantineStatus(
	ctx context.Context,
	q db.DBTX,
	workspaceID, batchID uuid.UUID,
	status domain.BatchStatus,
	quarantineReason *string,
	now time.Time,
) (domain.Batch, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.batches
		SET status = $3,
		    quarantine_reason = $4,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $5::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+batchColumns,
		workspaceID, batchID, string(status), quarantineReason, now,
	)
	return scanBatch(row)
}

// UpdateItemAssetStatus updates asset_status on a locked reusable_asset item and increments version.
func (r *PostgresRepository) UpdateItemAssetStatus(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
	assetStatus domain.AssetStatus,
	now time.Time,
) (domain.Item, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.items
		SET asset_status = $3,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $4::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+itemColumnsPlain,
		workspaceID, itemID, string(assetStatus), now,
	)
	return scanItem(row)
}

// InsertMovement appends an immutable row to magatzem.inventory_movements.
func (r *PostgresRepository) InsertMovement(
	ctx context.Context,
	q db.DBTX,
	m domain.Movement,
) (domain.Movement, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.inventory_movements (
			id, workspace_id, item_id, location_id, target_location_id,
			batch_id, rfid_tag_id, restock_order_id, cycle_count_id, scan_session_id,
			movement_kind, capture_method, qty_delta, qty_before, qty_after,
			unit_cost, unit_sale_price, currency, reason,
			actor_user_id, integration_token_id, operation_id, occurred_at, created_at
		)
		VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, $10,
			$11, $12, $13, $14, $15,
			$16::numeric(12,2), $17::numeric(12,2), $18, $19,
			$20, $21, $22, $23, $24
		)
		RETURNING `+movementColumns,
		m.ID, m.WorkspaceID, m.ItemID, m.LocationID, m.TargetLocationID,
		m.BatchID, m.RFIDTagID, m.RestockOrderID, m.CycleCountID, m.ScanSessionID,
		string(m.MovementKind), string(m.CaptureMethod), m.QtyDelta, m.QtyBefore, m.QtyAfter,
		m.UnitCost, m.UnitSalePrice, m.Currency, m.Reason,
		m.ActorUserID, m.IntegrationTokenID, m.OperationID, m.OccurredAt, m.CreatedAt,
	)
	saved, err := scanMovement(row)
	if err != nil {
		return domain.Movement{}, classifyPgError(err)
	}
	return saved, nil
}

// ListItemMovements returns paginated chronological Kardex entries for itemID within workspaceID.
func (r *PostgresRepository) ListItemMovements(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
	filter MovementFilter,
	limit, offset int,
) ([]domain.Movement, int, error) {
	conds := []string{"workspace_id = $1", "item_id = $2"}
	args := []any{workspaceID, itemID}

	if filter.LocationID != nil {
		args = append(args, *filter.LocationID)
		conds = append(conds, fmt.Sprintf("location_id = $%d", len(args)))
	}
	if filter.MovementKind != nil {
		args = append(args, string(*filter.MovementKind))
		conds = append(conds, fmt.Sprintf("movement_kind = $%d", len(args)))
	}
	if filter.BatchID != nil {
		args = append(args, *filter.BatchID)
		conds = append(conds, fmt.Sprintf("batch_id = $%d", len(args)))
	}
	where := strings.Join(conds, " AND ")

	var total int
	if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM magatzem.inventory_movements WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, limit, offset)
	query := fmt.Sprintf(
		"SELECT "+movementColumns+" FROM magatzem.inventory_movements WHERE "+where+
			" ORDER BY occurred_at DESC, id DESC LIMIT $%d OFFSET $%d",
		len(args)-1, len(args),
	)

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var movements []domain.Movement
	for rows.Next() {
		m, err := scanMovement(rows)
		if err != nil {
			return nil, 0, err
		}
		movements = append(movements, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if movements == nil {
		movements = []domain.Movement{}
	}
	return movements, total, nil
}
