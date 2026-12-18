package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// ActiveItemSnapshot holds exact item stock, cost, and supplier lead-time data in the workspace currency.
type ActiveItemSnapshot struct {
	ItemID            uuid.UUID
	SKU               *string
	Name              string
	Category          string
	MinStock          int
	ParLevel          int
	SafetyStockDays   int
	LastUnitCost      *string
	LastSalePrice     *string
	OrderingCost      *string
	HoldingCostAnnual *string
	LeadTimeDays      int
	CurrentQty        int64
}

// ItemOutflowAggregate holds exact PostgreSQL NUMERIC(18,2)::text sums for an item over a window.
type ItemOutflowAggregate struct {
	ItemID           uuid.UUID
	TotalOutflowQty  int64
	ConsumptionValue string
	COGSValue        string
	GrossMarginValue string
	HasGMROIPairs    bool
}

// PostgresRepository implements read-only analytics queries over PostgreSQL Kardex and stock data.
type PostgresRepository struct{}

// NewPostgresRepository creates an analytics PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

// ListActiveItemSnapshots returns all active items with current total stock and supplier lead time.
// Monetary attributes are included only when i.currency matches currency so distinct currencies are never mixed.
func (r *PostgresRepository) ListActiveItemSnapshots(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	currency string,
) ([]ActiveItemSnapshot, error) {
	rows, err := q.Query(ctx, `
		SELECT i.id, i.sku, i.name, i.category, i.min_stock, i.par_level, i.safety_stock_days,
		       CASE WHEN i.currency = $2 THEN i.last_unit_cost::text ELSE NULL END,
		       CASE WHEN i.currency = $2 THEN i.last_sale_price::text ELSE NULL END,
		       CASE WHEN i.currency = $2 THEN i.ordering_cost::text ELSE NULL END,
		       CASE WHEN i.currency = $2 THEN i.holding_cost_annual::text ELSE NULL END,
		       COALESCE(s.avg_lead_time_days, 0)::int AS lead_time_days,
		       COALESCE(b.total_qty, 0)::bigint AS current_qty
		FROM magatzem.items i
		LEFT JOIN magatzem.suppliers s
		  ON s.workspace_id = i.workspace_id AND s.id = i.preferred_supplier_id
		LEFT JOIN (
			SELECT workspace_id, item_id, COALESCE(SUM(qty_on_hand), 0)::bigint AS total_qty
			FROM magatzem.stock_balances
			WHERE workspace_id = $1
			GROUP BY workspace_id, item_id
		) b ON b.workspace_id = i.workspace_id AND b.item_id = i.id
		WHERE i.workspace_id = $1
		  AND i.status = 'active'
		ORDER BY i.id ASC
	`, workspaceID, currency)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ActiveItemSnapshot{}
	for rows.Next() {
		var s ActiveItemSnapshot
		if err := rows.Scan(
			&s.ItemID, &s.SKU, &s.Name, &s.Category, &s.MinStock, &s.ParLevel, &s.SafetyStockDays,
			&s.LastUnitCost, &s.LastSalePrice, &s.OrderingCost, &s.HoldingCostAnnual,
			&s.LeadTimeDays, &s.CurrentQty,
		); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// AggregateOutflows returns per-item consumption value, COGS, and gross margin over [since, now]
// restricted to currency, with gross margin and GMROI gated strictly on 'sale_out' movements.
func (r *PostgresRepository) AggregateOutflows(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	since time.Time,
	currency string,
) (map[uuid.UUID]ItemOutflowAggregate, error) {
	rows, err := q.Query(ctx, `
		SELECT m.item_id,
		       COALESCE(SUM(ABS(m.qty_delta)), 0)::bigint AS total_outflow_qty,
		       ROUND(COALESCE(SUM(
		           ABS(m.qty_delta)::numeric * COALESCE(
		               CASE WHEN m.currency = $3 THEN m.unit_sale_price END,
		               CASE WHEN m.currency = $3 THEN m.unit_cost END,
		               CASE WHEN i.currency = $3 THEN i.last_sale_price END,
		               CASE WHEN i.currency = $3 THEN i.last_unit_cost END,
		               0
		           )
		       ), 0), 2)::text AS consumption_value,
		       ROUND(COALESCE(SUM(
		           CASE
		               WHEN COALESCE(CASE WHEN m.currency = $3 THEN m.unit_cost END, CASE WHEN i.currency = $3 THEN i.last_unit_cost END) IS NOT NULL
		               THEN ABS(m.qty_delta)::numeric * COALESCE(CASE WHEN m.currency = $3 THEN m.unit_cost END, CASE WHEN i.currency = $3 THEN i.last_unit_cost END)
		               ELSE 0
		           END
		       ), 0), 2)::text AS cogs_value,
		       ROUND(COALESCE(SUM(
		           CASE
		               WHEN m.movement_kind = 'sale_out'
		                AND COALESCE(CASE WHEN m.currency = $3 THEN m.unit_sale_price END, CASE WHEN i.currency = $3 THEN i.last_sale_price END) IS NOT NULL
		                AND COALESCE(CASE WHEN m.currency = $3 THEN m.unit_cost END, CASE WHEN i.currency = $3 THEN i.last_unit_cost END) IS NOT NULL
		               THEN ABS(m.qty_delta)::numeric * (
		                   COALESCE(CASE WHEN m.currency = $3 THEN m.unit_sale_price END, CASE WHEN i.currency = $3 THEN i.last_sale_price END) -
		                   COALESCE(CASE WHEN m.currency = $3 THEN m.unit_cost END, CASE WHEN i.currency = $3 THEN i.last_unit_cost END)
		               )
		               ELSE 0
		           END
		       ), 0), 2)::text AS gross_margin_value,
		       BOOL_OR(
		           m.movement_kind = 'sale_out'
		           AND COALESCE(CASE WHEN m.currency = $3 THEN m.unit_sale_price END, CASE WHEN i.currency = $3 THEN i.last_sale_price END) IS NOT NULL
		           AND COALESCE(CASE WHEN m.currency = $3 THEN m.unit_cost END, CASE WHEN i.currency = $3 THEN i.last_unit_cost END) IS NOT NULL
		       ) AS has_gmroi_pairs
		FROM magatzem.inventory_movements m
		JOIN magatzem.items i
		  ON i.workspace_id = m.workspace_id AND i.id = m.item_id
		WHERE m.workspace_id = $1
		  AND m.movement_kind IN ('usage_out', 'sale_out')
		  AND m.occurred_at >= $2
		GROUP BY m.item_id
	`, workspaceID, since, currency)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uuid.UUID]ItemOutflowAggregate)
	for rows.Next() {
		var agg ItemOutflowAggregate
		if err := rows.Scan(
			&agg.ItemID,
			&agg.TotalOutflowQty,
			&agg.ConsumptionValue,
			&agg.COGSValue,
			&agg.GrossMarginValue,
			&agg.HasGMROIPairs,
		); err != nil {
			return nil, err
		}
		out[agg.ItemID] = agg
	}
	return out, rows.Err()
}

// ListActiveItemsWithRecentActivity90d returns item IDs that recorded purchase_in, usage_out,
// or sale_out movements since since (used to detect dead stock > 90d).
func (r *PostgresRepository) ListActiveItemsWithRecentActivity90d(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	since time.Time,
) (map[uuid.UUID]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT item_id
		FROM magatzem.inventory_movements
		WHERE workspace_id = $1
		  AND movement_kind IN ('usage_out', 'sale_out', 'purchase_in')
		  AND occurred_at >= $2
	`, workspaceID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	active := make(map[uuid.UUID]bool)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		active[id] = true
	}
	return active, rows.Err()
}
