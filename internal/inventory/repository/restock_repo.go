package repository

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// RestockOrderFilter scopes paginated restock order queries inside a workspace.
type RestockOrderFilter struct {
	Status     *domain.RestockOrderStatus
	SupplierID *uuid.UUID
}

const restockOrderColumns = `id, workspace_id, supplier_id, status, blind_receiving,
	notes, ordered_at, received_at, created_by_user_id, created_at, updated_at, version`

const restockOrderItemColumns = `id, workspace_id, order_id, item_id, destination_location_id,
	requested_qty, counted_qty, received_qty, discrepancy_qty,
	unit_cost::text, currency, batch_code, expires_at::text`

func scanRestockOrder(s rowScanner) (domain.RestockOrder, error) {
	var o domain.RestockOrder
	err := s.Scan(
		&o.ID,
		&o.WorkspaceID,
		&o.SupplierID,
		&o.Status,
		&o.BlindReceiving,
		&o.Notes,
		&o.OrderedAt,
		&o.ReceivedAt,
		&o.CreatedByUserID,
		&o.CreatedAt,
		&o.UpdatedAt,
		&o.Version,
	)
	return o, err
}

func scanRestockOrderItem(s rowScanner) (domain.RestockOrderItem, error) {
	var it domain.RestockOrderItem
	err := s.Scan(
		&it.ID,
		&it.WorkspaceID,
		&it.OrderID,
		&it.ItemID,
		&it.DestinationLocationID,
		&it.RequestedQty,
		&it.CountedQty,
		&it.ReceivedQty,
		&it.DiscrepancyQty,
		&it.UnitCost,
		&it.Currency,
		&it.BatchCode,
		&it.ExpiresAt,
	)
	return it, err
}

// ListRestockSuggestions returns active items below min_stock with suggestedQty > 0,
// grouped by preferred_supplier_id.
func (r *PostgresRepository) ListRestockSuggestions(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]domain.RestockSuggestionGroup, error) {
	rows, err := q.Query(ctx, `
		WITH item_totals AS (
			SELECT i.id AS item_id,
			       i.sku,
			       i.name,
			       i.base_unit,
			       i.default_location_id,
			       i.min_stock,
			       i.par_level,
			       i.preferred_supplier_id,
			       COALESCE(SUM(sb.qty_on_hand), 0)::bigint AS current_qty
			FROM magatzem.items i
			LEFT JOIN magatzem.stock_balances sb
			  ON sb.workspace_id = i.workspace_id AND sb.item_id = i.id
			WHERE i.workspace_id = $1
			  AND i.status = 'active'
			GROUP BY i.id, i.sku, i.name, i.base_unit, i.default_location_id, i.min_stock, i.par_level, i.preferred_supplier_id
		)
		SELECT t.item_id, t.sku, t.name, t.base_unit, t.default_location_id,
		       t.current_qty, t.min_stock, t.par_level,
		       GREATEST(t.par_level - t.current_qty, 0)::int AS suggested_qty,
		       s.id, s.name, s.phone_code, s.phone, s.avg_lead_time_days
		FROM item_totals t
		LEFT JOIN magatzem.suppliers s
		  ON s.workspace_id = $1 AND s.id = t.preferred_supplier_id
		WHERE t.current_qty <= t.min_stock
		  AND GREATEST(t.par_level - t.current_qty, 0) > 0
		ORDER BY (s.id IS NULL) ASC, lower(btrim(COALESCE(s.name, ''))) ASC, s.id ASC NULLS LAST, lower(btrim(t.name)) ASC, t.item_id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	groups := []domain.RestockSuggestionGroup{}
	groupIdxByKey := make(map[uuid.UUID]int)
	nilGroupIdx := -1

	for rows.Next() {
		var item domain.RestockSuggestionItem
		var supID *uuid.UUID
		var supName, phoneCode, phone *string
		var leadDays *int
		if err := rows.Scan(
			&item.ItemID, &item.SKU, &item.Name, &item.BaseUnit, &item.DefaultLocationID,
			&item.CurrentQty, &item.MinStock, &item.ParLevel, &item.SuggestedQty,
			&supID, &supName, &phoneCode, &phone, &leadDays,
		); err != nil {
			return nil, err
		}

		var idx int
		if supID == nil {
			if nilGroupIdx == -1 {
				nilGroupIdx = len(groups)
				groups = append(groups, domain.RestockSuggestionGroup{
					Items: []domain.RestockSuggestionItem{},
				})
			}
			idx = nilGroupIdx
		} else {
			var ok bool
			idx, ok = groupIdxByKey[*supID]
			if !ok {
				idx = len(groups)
				groupIdxByKey[*supID] = idx
				supCopy := *supID
				groups = append(groups, domain.RestockSuggestionGroup{
					SupplierID:      &supCopy,
					SupplierName:    supName,
					PhoneCode:       phoneCode,
					Phone:           phone,
					AvgLeadTimeDays: leadDays,
					Items:           []domain.RestockSuggestionItem{},
				})
			}
		}
		groups[idx].Items = append(groups[idx].Items, item)
	}
	return groups, rows.Err()
}

// ListRestockOrders returns paginated restock orders and their items within workspaceID.
func (r *PostgresRepository) ListRestockOrders(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	filter RestockOrderFilter,
	limit, offset int,
) ([]domain.RestockOrderWithItems, int, error) {
	conds := []string{"workspace_id = $1"}
	args := []any{workspaceID}
	if filter.Status != nil {
		args = append(args, string(*filter.Status))
		conds = append(conds, fmt.Sprintf("status = $%d", len(args)))
	}
	if filter.SupplierID != nil {
		args = append(args, *filter.SupplierID)
		conds = append(conds, fmt.Sprintf("supplier_id = $%d", len(args)))
	}
	where := strings.Join(conds, " AND ")

	var total int
	if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM magatzem.restock_orders WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, limit, offset)
	query := fmt.Sprintf(
		"SELECT "+restockOrderColumns+" FROM magatzem.restock_orders WHERE "+where+
			" ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d",
		len(args)-1, len(args),
	)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	orders := []domain.RestockOrderWithItems{}
	orderIDs := []uuid.UUID{}
	idxByID := make(map[uuid.UUID]int)
	for rows.Next() {
		o, err := scanRestockOrder(rows)
		if err != nil {
			return nil, 0, err
		}
		idxByID[o.ID] = len(orders)
		orderIDs = append(orderIDs, o.ID)
		orders = append(orders, domain.RestockOrderWithItems{
			RestockOrder: o,
			Items:        []domain.RestockOrderItem{},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(orderIDs) == 0 {
		return orders, total, nil
	}

	itemRows, err := q.Query(ctx, `
		SELECT `+restockOrderItemColumns+`
		FROM magatzem.restock_order_items
		WHERE workspace_id = $1 AND order_id = ANY($2::uuid[])
		ORDER BY item_id ASC, id ASC
	`, workspaceID, orderIDs)
	if err != nil {
		return nil, 0, err
	}
	defer itemRows.Close()

	for itemRows.Next() {
		it, err := scanRestockOrderItem(itemRows)
		if err != nil {
			return nil, 0, err
		}
		if idx, ok := idxByID[it.OrderID]; ok {
			orders[idx].Items = append(orders[idx].Items, it)
		}
	}
	return orders, total, itemRows.Err()
}

// GetRestockOrderForUpdate locks and returns a restock order header scoped to workspaceID.
func (r *PostgresRepository) GetRestockOrderForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, orderID uuid.UUID,
) (domain.RestockOrder, error) {
	row := q.QueryRow(ctx, `
		SELECT `+restockOrderColumns+`
		FROM magatzem.restock_orders
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, orderID)
	return scanRestockOrder(row)
}

// ListRestockOrderItems returns all line items for orderID inside workspaceID.
func (r *PostgresRepository) ListRestockOrderItems(
	ctx context.Context,
	q db.DBTX,
	workspaceID, orderID uuid.UUID,
) ([]domain.RestockOrderItem, error) {
	rows, err := q.Query(ctx, `
		SELECT `+restockOrderItemColumns+`
		FROM magatzem.restock_order_items
		WHERE workspace_id = $1 AND order_id = $2
		ORDER BY item_id ASC, id ASC
		FOR UPDATE
	`, workspaceID, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []domain.RestockOrderItem{}
	for rows.Next() {
		it, err := scanRestockOrderItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// InsertRestockOrder inserts a new restock order header.
func (r *PostgresRepository) InsertRestockOrder(
	ctx context.Context,
	q db.DBTX,
	o domain.RestockOrder,
) (domain.RestockOrder, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.restock_orders (
			id, workspace_id, supplier_id, status, blind_receiving, notes,
			ordered_at, received_at, created_by_user_id, created_at, updated_at, version
		)
		VALUES ($1, $2, $3, $4, $5, $6, NULL, NULL, $7, $8, $8, 1)
		RETURNING `+restockOrderColumns,
		o.ID, o.WorkspaceID, o.SupplierID, string(o.Status), o.BlindReceiving, o.Notes, o.CreatedByUserID, o.CreatedAt,
	)
	saved, err := scanRestockOrder(row)
	if err != nil {
		return domain.RestockOrder{}, classifyPgError(err)
	}
	return saved, nil
}

// UpdateRestockOrder updates editable header fields on a locked restock order and increments version.
func (r *PostgresRepository) UpdateRestockOrder(
	ctx context.Context,
	q db.DBTX,
	o domain.RestockOrder,
	now time.Time,
) (domain.RestockOrder, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.restock_orders
		SET supplier_id = $3,
		    status = $4,
		    blind_receiving = $5,
		    notes = $6,
		    updated_at = GREATEST(updated_at, $7::timestamptz),
		    version = version + 1
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+restockOrderColumns,
		o.WorkspaceID, o.ID, o.SupplierID, string(o.Status), o.BlindReceiving, o.Notes, now,
	)
	updated, err := scanRestockOrder(row)
	if err != nil {
		return domain.RestockOrder{}, classifyPgError(err)
	}
	return updated, nil
}

// MarkRestockOrderSent transitions a locked draft order to sent.
func (r *PostgresRepository) MarkRestockOrderSent(
	ctx context.Context,
	q db.DBTX,
	workspaceID, orderID uuid.UUID,
	orderedAt time.Time,
) (domain.RestockOrder, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.restock_orders
		SET status = 'sent',
		    ordered_at = COALESCE(ordered_at, $3),
		    updated_at = GREATEST(updated_at, $3::timestamptz),
		    version = version + 1
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+restockOrderColumns,
		workspaceID, orderID, orderedAt,
	)
	return scanRestockOrder(row)
}

// MarkRestockOrderReceived transitions a locked order to received.
func (r *PostgresRepository) MarkRestockOrderReceived(
	ctx context.Context,
	q db.DBTX,
	workspaceID, orderID uuid.UUID,
	receivedAt time.Time,
) (domain.RestockOrder, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.restock_orders
		SET status = 'received',
		    received_at = $3,
		    updated_at = GREATEST(updated_at, $3::timestamptz),
		    version = version + 1
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+restockOrderColumns,
		workspaceID, orderID, receivedAt,
	)
	return scanRestockOrder(row)
}

// InsertRestockOrderItem inserts a line item into magatzem.restock_order_items.
func (r *PostgresRepository) InsertRestockOrderItem(
	ctx context.Context,
	q db.DBTX,
	it domain.RestockOrderItem,
) (domain.RestockOrderItem, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.restock_order_items (
			id, workspace_id, order_id, item_id, destination_location_id,
			requested_qty, counted_qty, received_qty, discrepancy_qty,
			unit_cost, currency, batch_code, expires_at
		)
		VALUES (
			$1, $2, $3, $4, $5,
			$6, NULL, 0, NULL,
			$7::numeric(12,2), $8, $9, $10::date
		)
		RETURNING `+restockOrderItemColumns,
		it.ID, it.WorkspaceID, it.OrderID, it.ItemID, it.DestinationLocationID,
		it.RequestedQty, it.UnitCost, it.Currency, it.BatchCode, it.ExpiresAt,
	)
	saved, err := scanRestockOrderItem(row)
	if err != nil {
		return domain.RestockOrderItem{}, classifyPgError(err)
	}
	return saved, nil
}

// UpdateRestockOrderItemReceipt updates counted_qty, received_qty, discrepancy_qty, and metadata on receiving.
func (r *PostgresRepository) UpdateRestockOrderItemReceipt(
	ctx context.Context,
	q db.DBTX,
	it domain.RestockOrderItem,
) (domain.RestockOrderItem, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.restock_order_items
		SET destination_location_id = $3,
		    counted_qty = $4,
		    received_qty = $5,
		    discrepancy_qty = $6,
		    unit_cost = $7::numeric(12,2),
		    currency = $8,
		    batch_code = $9,
		    expires_at = $10::date
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+restockOrderItemColumns,
		it.WorkspaceID, it.ID, it.DestinationLocationID,
		it.CountedQty, it.ReceivedQty, it.DiscrepancyQty,
		it.UnitCost, it.Currency, it.BatchCode, it.ExpiresAt,
	)
	updated, err := scanRestockOrderItem(row)
	if err != nil {
		return domain.RestockOrderItem{}, classifyPgError(err)
	}
	return updated, nil
}

// DeleteRestockOrderItemsForOrder removes all line items for a draft restock order prior to replacement.
func (r *PostgresRepository) DeleteRestockOrderItemsForOrder(
	ctx context.Context,
	q db.DBTX,
	workspaceID, orderID uuid.UUID,
) error {
	_, err := q.Exec(ctx, `
		DELETE FROM magatzem.restock_order_items
		WHERE workspace_id = $1 AND order_id = $2
	`, workspaceID, orderID)
	return err
}
