package repository

import (
	"context"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// LockTemplateApply acquires a workspace-scoped transaction advisory lock so concurrent
// starter template applies serialize cleanly and preserve idempotency.
func (r *PostgresRepository) LockTemplateApply(ctx context.Context, tx db.DBTX, workspaceID uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mag_tpl_apply'), hashtext($1::text))`, workspaceID)
	return err
}

// GetAlertsSummary aggregates the 6 actionable dashboard counts for workspaceID using localToday.
func (r *PostgresRepository) GetAlertsSummary(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	localToday string,
) (domain.AlertsSummary, error) {
	var out domain.AlertsSummary

	if err := q.QueryRow(ctx, `
		WITH item_totals AS (
			SELECT i.id,
			       i.min_stock,
			       COALESCE(SUM(sb.qty_on_hand), 0)::bigint AS total_qty
			FROM magatzem.items i
			LEFT JOIN magatzem.stock_balances sb
			  ON sb.workspace_id = i.workspace_id AND sb.item_id = i.id
			WHERE i.workspace_id = $1 AND i.status = 'active'
			GROUP BY i.id, i.min_stock
		)
		SELECT
			COALESCE(COUNT(*) FILTER (WHERE total_qty <= 0), 0)::int,
			COALESCE(COUNT(*) FILTER (WHERE total_qty > 0 AND total_qty <= min_stock), 0)::int
		FROM item_totals
	`, workspaceID).Scan(&out.OutOfStockCount, &out.LowStockCount); err != nil {
		return domain.AlertsSummary{}, err
	}

	if err := q.QueryRow(ctx, `
		SELECT
			COALESCE(COUNT(*) FILTER (WHERE expires_at < $2::date), 0)::int,
			COALESCE(COUNT(*) FILTER (WHERE expires_at >= $2::date AND expires_at <= ($2::date + INTERVAL '30 days')::date), 0)::int
		FROM magatzem.batches
		WHERE workspace_id = $1
		  AND status = 'active'
		  AND qty_remaining > 0
	`, workspaceID, localToday).Scan(&out.ExpiredCount, &out.Expiring30dCount); err != nil {
		return domain.AlertsSummary{}, err
	}

	if err := q.QueryRow(ctx, `
		SELECT COUNT(*)::int
		FROM magatzem.incidents
		WHERE workspace_id = $1 AND status = 'open'
	`, workspaceID).Scan(&out.OpenIncidentsCount); err != nil {
		return domain.AlertsSummary{}, err
	}

	if err := q.QueryRow(ctx, `
		SELECT COUNT(*)::int
		FROM magatzem.sync_operation_receipts
		WHERE workspace_id = $1
		  AND status IN ('conflict', 'rejected')
		  AND resolved_at IS NULL
	`, workspaceID).Scan(&out.PendingReviewCount); err != nil {
		return domain.AlertsSummary{}, err
	}

	return out, nil
}

// GetLocationByCode retrieves a location by case-insensitive trimmed code within workspaceID.
func (r *PostgresRepository) GetLocationByCode(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	code string,
) (domain.Location, error) {
	row := q.QueryRow(ctx, `
		SELECT `+locationColumns+`
		FROM magatzem.locations
		WHERE workspace_id = $1 AND lower(btrim(code)) = lower(btrim($2))
	`, workspaceID, code)
	return scanLocation(row)
}

// ExistingTemplateItemCodes returns the subset of codes already present on magatzem.items in workspaceID.
func (r *PostgresRepository) ExistingTemplateItemCodes(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	codes []string,
) (map[string]bool, error) {
	existing := make(map[string]bool, len(codes))
	if len(codes) == 0 {
		return existing, nil
	}
	rows, err := q.Query(ctx, `
		SELECT template_item_code
		FROM magatzem.items
		WHERE workspace_id = $1 AND template_item_code = ANY($2::text[])
	`, workspaceID, codes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		existing[code] = true
	}
	return existing, rows.Err()
}
