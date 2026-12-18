package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

const cycleCountColumns = `id, workspace_id, location_id, abc_scope, status,
	started_by_user_id, completed_at, created_at, updated_at, version`

const cycleCountLineColumns = `id, workspace_id, cycle_count_id, item_id, location_id,
	system_qty_snapshot, counted_qty, delta, resolution`

func scanCycleCount(s rowScanner) (domain.CycleCount, error) {
	var cc domain.CycleCount
	err := s.Scan(
		&cc.ID,
		&cc.WorkspaceID,
		&cc.LocationID,
		&cc.ABCScope,
		&cc.Status,
		&cc.StartedByUserID,
		&cc.CompletedAt,
		&cc.CreatedAt,
		&cc.UpdatedAt,
		&cc.Version,
	)
	return cc, err
}

func scanCycleCountLine(s rowScanner) (domain.CycleCountLine, error) {
	var l domain.CycleCountLine
	err := s.Scan(
		&l.ID,
		&l.WorkspaceID,
		&l.CycleCountID,
		&l.ItemID,
		&l.LocationID,
		&l.SystemQtySnapshot,
		&l.CountedQty,
		&l.Delta,
		&l.Resolution,
	)
	return l, err
}

// InsertCycleCount creates a new in_progress cycle_counts row inside the caller's transaction.
func (r *PostgresRepository) InsertCycleCount(
	ctx context.Context,
	q db.DBTX,
	cc domain.CycleCount,
) (domain.CycleCount, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.cycle_counts (
			id, workspace_id, location_id, abc_scope, status,
			started_by_user_id, completed_at, created_at, updated_at, version
		)
		VALUES ($1, $2, $3, $4, 'in_progress', $5, NULL, $6, $6, 1)
		RETURNING `+cycleCountColumns,
		cc.ID, cc.WorkspaceID, cc.LocationID, string(cc.ABCScope), cc.StartedByUserID, cc.CreatedAt,
	)
	saved, err := scanCycleCount(row)
	if err != nil {
		return domain.CycleCount{}, classifyPgError(err)
	}
	return saved, nil
}

// GetCycleCountForUpdate locks and returns a cycle count header scoped to workspaceID.
func (r *PostgresRepository) GetCycleCountForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, cycleCountID uuid.UUID,
) (domain.CycleCount, error) {
	row := q.QueryRow(ctx, `
		SELECT `+cycleCountColumns+`
		FROM magatzem.cycle_counts
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, cycleCountID)
	return scanCycleCount(row)
}

// CompleteCycleCount transitions a locked cycle_counts row to completed and increments version.
func (r *PostgresRepository) CompleteCycleCount(
	ctx context.Context,
	q db.DBTX,
	workspaceID, cycleCountID uuid.UUID,
	completedAt time.Time,
) (domain.CycleCount, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.cycle_counts
		SET status = 'completed',
		    completed_at = $3,
		    updated_at = GREATEST(updated_at, $3::timestamptz),
		    version = version + 1
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+cycleCountColumns,
		workspaceID, cycleCountID, completedAt,
	)
	return scanCycleCount(row)
}

// InsertCycleCountLine inserts a resolved cycle_count_lines row inside the caller's transaction.
func (r *PostgresRepository) InsertCycleCountLine(
	ctx context.Context,
	q db.DBTX,
	line domain.CycleCountLine,
) (domain.CycleCountLine, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.cycle_count_lines (
			id, workspace_id, cycle_count_id, item_id, location_id,
			system_qty_snapshot, counted_qty, delta, resolution
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+cycleCountLineColumns,
		line.ID, line.WorkspaceID, line.CycleCountID, line.ItemID, line.LocationID,
		line.SystemQtySnapshot, line.CountedQty, line.Delta, string(line.Resolution),
	)
	saved, err := scanCycleCountLine(row)
	if err != nil {
		return domain.CycleCountLine{}, classifyPgError(err)
	}
	return saved, nil
}

// ListCycleCountLines returns all lines belonging to cycleCountID within workspaceID.
func (r *PostgresRepository) ListCycleCountLines(
	ctx context.Context,
	q db.DBTX,
	workspaceID, cycleCountID uuid.UUID,
) ([]domain.CycleCountLine, error) {
	rows, err := q.Query(ctx, `
		SELECT `+cycleCountLineColumns+`
		FROM magatzem.cycle_count_lines
		WHERE workspace_id = $1 AND cycle_count_id = $2
		ORDER BY item_id ASC, location_id ASC
	`, workspaceID, cycleCountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	lines := []domain.CycleCountLine{}
	for rows.Next() {
		l, err := scanCycleCountLine(rows)
		if err != nil {
			return nil, err
		}
		lines = append(lines, l)
	}
	return lines, rows.Err()
}
