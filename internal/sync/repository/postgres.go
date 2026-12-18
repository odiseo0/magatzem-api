package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
	"github.com/odiseo0/magatzem-api/internal/sync/domain"
)

// PostgresRepository implements sync read snapshots, incremental change queries,
// and operation receipt persistence using caller-supplied db.DBTX.
type PostgresRepository struct{}

// NewPostgresRepository creates a sync PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

// GetMaxSyncCursor returns the highest sync_change_log seq visible for workspaceID and audiences,
// or 0 if no matching changes exist yet.
func (r *PostgresRepository) GetMaxSyncCursor(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	audiences []string,
) (int64, error) {
	if len(audiences) == 0 {
		return 0, nil
	}
	var cursor int64
	err := q.QueryRow(ctx, `
		SELECT COALESCE(MAX(seq), 0)
		FROM magatzem.sync_change_log
		WHERE workspace_id = $1 AND audience = ANY($2::text[])
	`, workspaceID, audiences).Scan(&cursor)
	return cursor, err
}

// ListAllLocations returns all workspace locations ordered deterministically.
func (r *PostgresRepository) ListAllLocations(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.Location, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, parent_id, name, code, location_type, location_role,
		       qr_token, rfid_epc, map_x::text, map_y::text, status, created_at, updated_at, version
		FROM magatzem.locations
		WHERE workspace_id = $1
		ORDER BY lower(btrim(code)) ASC, id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.Location{}
	for rows.Next() {
		var loc invdomain.Location
		if err := rows.Scan(
			&loc.ID, &loc.WorkspaceID, &loc.ParentID, &loc.Name, &loc.Code,
			&loc.LocationType, &loc.LocationRole, &loc.QRToken, &loc.RFIDEPC,
			&loc.MapX, &loc.MapY, &loc.Status, &loc.CreatedAt, &loc.UpdatedAt, &loc.Version,
		); err != nil {
			return nil, err
		}
		out = append(out, loc)
	}
	return out, rows.Err()
}

// ListAllSuppliers returns all workspace suppliers ordered deterministically.
func (r *PostgresRepository) ListAllSuppliers(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.Supplier, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, name, phone_code, phone, email, avg_lead_time_days,
		       notes, status, created_at, updated_at, version
		FROM magatzem.suppliers
		WHERE workspace_id = $1
		ORDER BY lower(btrim(name)) ASC, id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.Supplier{}
	for rows.Next() {
		var sup invdomain.Supplier
		if err := rows.Scan(
			&sup.ID, &sup.WorkspaceID, &sup.Name, &sup.PhoneCode, &sup.Phone,
			&sup.Email, &sup.AvgLeadTimeDays, &sup.Notes, &sup.Status,
			&sup.CreatedAt, &sup.UpdatedAt, &sup.Version,
		); err != nil {
			return nil, err
		}
		out = append(out, sup)
	}
	return out, rows.Err()
}

// ListAllItems returns all workspace catalog items ordered deterministically.
func (r *PostgresRepository) ListAllItems(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.Item, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, sku, barcode, qr_token, name, photo_media_id, template_item_code,
		       item_kind, category, custom_attributes, base_unit, pack_size_note,
		       min_stock, par_level, safety_stock_days,
		       ordering_cost::text, holding_cost_annual::text,
		       preferred_supplier_id, default_location_id,
		       asset_status, maintenance_notes, next_maintenance_date::text,
		       last_unit_cost::text, last_sale_price::text, currency,
		       notes, status, created_at, updated_at, version
		FROM magatzem.items
		WHERE workspace_id = $1
		ORDER BY lower(btrim(name)) ASC, id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.Item{}
	for rows.Next() {
		var item invdomain.Item
		var rawAttrs []byte
		if err := rows.Scan(
			&item.ID, &item.WorkspaceID, &item.SKU, &item.Barcode, &item.QRToken,
			&item.Name, &item.PhotoMediaID, &item.TemplateItemCode,
			&item.ItemKind, &item.Category, &rawAttrs, &item.BaseUnit, &item.PackSizeNote,
			&item.MinStock, &item.ParLevel, &item.SafetyStockDays,
			&item.OrderingCost, &item.HoldingCostAnnual, &item.PreferredSupplierID, &item.DefaultLocationID,
			&item.AssetStatus, &item.MaintenanceNotes, &item.NextMaintenanceDate,
			&item.LastUnitCost, &item.LastSalePrice, &item.Currency,
			&item.Notes, &item.Status, &item.CreatedAt, &item.UpdatedAt, &item.Version,
		); err != nil {
			return nil, err
		}
		if len(rawAttrs) > 0 {
			if err := json.Unmarshal(rawAttrs, &item.CustomAttributes); err != nil {
				return nil, fmt.Errorf("unmarshal custom_attributes: %w", err)
			}
		}
		if item.CustomAttributes == nil {
			item.CustomAttributes = map[string]any{}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListAllItemUOMs returns all workspace Multi-UOM conversions ordered deterministically.
func (r *PostgresRepository) ListAllItemUOMs(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.ItemUOM, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, item_id, uom_code, uom_label, factor_to_base,
		       barcode, usage_role, created_at, updated_at, version
		FROM magatzem.item_uoms
		WHERE workspace_id = $1
		ORDER BY item_id ASC, factor_to_base ASC, id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.ItemUOM{}
	for rows.Next() {
		var u invdomain.ItemUOM
		if err := rows.Scan(
			&u.ID, &u.WorkspaceID, &u.ItemID, &u.UOMCode, &u.UOMLabel, &u.FactorToBase,
			&u.Barcode, &u.UsageRole, &u.CreatedAt, &u.UpdatedAt, &u.Version,
		); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListAllStockBalances returns all workspace stock balances ordered deterministically.
func (r *PostgresRepository) ListAllStockBalances(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.StockBalance, error) {
	rows, err := q.Query(ctx, `
		SELECT workspace_id, item_id, location_id, qty_on_hand, updated_at
		FROM magatzem.stock_balances
		WHERE workspace_id = $1
		ORDER BY item_id ASC, location_id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.StockBalance{}
	for rows.Next() {
		var sb invdomain.StockBalance
		if err := rows.Scan(&sb.WorkspaceID, &sb.ItemID, &sb.LocationID, &sb.QtyOnHand, &sb.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, sb)
	}
	return out, rows.Err()
}

// ListAllBatches returns all workspace batches ordered deterministically.
func (r *PostgresRepository) ListAllBatches(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.Batch, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, item_id, location_id, batch_code, expires_at::text,
		       qty_remaining, status, quarantine_reason, created_at, updated_at, version
		FROM magatzem.batches
		WHERE workspace_id = $1
		ORDER BY item_id ASC, expires_at ASC, id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.Batch{}
	for rows.Next() {
		var b invdomain.Batch
		if err := rows.Scan(
			&b.ID, &b.WorkspaceID, &b.ItemID, &b.LocationID, &b.BatchCode, &b.ExpiresAt,
			&b.QtyRemaining, &b.Status, &b.QuarantineReason, &b.CreatedAt, &b.UpdatedAt, &b.Version,
		); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListChanges returns ordered incremental sync changes strictly after cursor for audiences.
func (r *PostgresRepository) ListChanges(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	audiences []string,
	cursor int64,
	limit int,
) ([]domain.SyncChange, bool, error) {
	if len(audiences) == 0 || limit <= 0 {
		return []domain.SyncChange{}, false, nil
	}
	rows, err := q.Query(ctx, `
		SELECT seq, audience, entity_type, entity_id, change_kind, payload_json, occurred_at
		FROM magatzem.sync_change_log
		WHERE workspace_id = $1
		  AND audience = ANY($2::text[])
		  AND seq > $3
		ORDER BY seq ASC
		LIMIT $4
	`, workspaceID, audiences, cursor, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	out := make([]domain.SyncChange, 0, min(limit, 64))
	hasMore := false
	for rows.Next() {
		var ch domain.SyncChange
		var rawPayload []byte
		if err := rows.Scan(
			&ch.Seq, &ch.Audience, &ch.EntityType, &ch.EntityID,
			&ch.ChangeKind, &rawPayload, &ch.OccurredAt,
		); err != nil {
			return nil, false, err
		}
		if len(rawPayload) == 0 {
			ch.Payload = json.RawMessage("{}")
		} else {
			cp := make([]byte, len(rawPayload))
			copy(cp, rawPayload)
			ch.Payload = json.RawMessage(cp)
		}
		if len(out) == limit {
			hasMore = true
			break
		}
		out = append(out, ch)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return out, hasMore, nil
}

// GetWorkspaceChangeLogBounds returns the lowest and highest sync_change_log seq visible to audiences.
func (r *PostgresRepository) GetWorkspaceChangeLogBounds(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	audiences []string,
) (int64, int64, error) {
	if len(audiences) == 0 {
		return 0, 0, nil
	}
	var minSeq, maxSeq int64
	err := q.QueryRow(ctx, `
		SELECT COALESCE(MIN(seq), 0)::bigint, COALESCE(MAX(seq), 0)::bigint
		FROM magatzem.sync_change_log
		WHERE workspace_id = $1
		  AND audience = ANY($2::text[])
	`, workspaceID, audiences).Scan(&minSeq, &maxSeq)
	return minSeq, maxSeq, err
}

// ListAllRFIDTags returns all RFID tags scoped by workspaceID ordered deterministically.
func (r *PostgresRepository) ListAllRFIDTags(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]rfiddomain.RFIDTag, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, epc, tid, tag_type, target_type,
		       item_id, item_uom_id, batch_id, location_id,
		       status, assigned_at, last_seen_at, created_at, updated_at, version
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1
		ORDER BY id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []rfiddomain.RFIDTag{}
	for rows.Next() {
		var t rfiddomain.RFIDTag
		if err := rows.Scan(
			&t.ID, &t.WorkspaceID, &t.EPC, &t.TID, &t.TagType, &t.TargetType,
			&t.ItemID, &t.ItemUOMID, &t.BatchID, &t.LocationID,
			&t.Status, &t.AssignedAt, &t.LastSeenAt, &t.CreatedAt, &t.UpdatedAt, &t.Version,
		); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListRecentMovements returns Kardex movements occurring since `since`, capped at `limit` most recent rows.
func (r *PostgresRepository) ListRecentMovements(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	since time.Time,
	limit int,
) ([]invdomain.Movement, error) {
	if limit <= 0 {
		return []invdomain.Movement{}, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, item_id, location_id, target_location_id,
		       batch_id, rfid_tag_id, restock_order_id, cycle_count_id, scan_session_id,
		       movement_kind, capture_method, qty_delta, qty_before, qty_after,
		       unit_cost::text, unit_sale_price::text, currency, reason,
		       actor_user_id, integration_token_id, operation_id, occurred_at, created_at
		FROM magatzem.inventory_movements
		WHERE workspace_id = $1 AND occurred_at >= $2
		ORDER BY occurred_at DESC, id DESC
		LIMIT $3
	`, workspaceID, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.Movement{}
	for rows.Next() {
		var m invdomain.Movement
		if err := rows.Scan(
			&m.ID, &m.WorkspaceID, &m.ItemID, &m.LocationID, &m.TargetLocationID,
			&m.BatchID, &m.RFIDTagID, &m.RestockOrderID, &m.CycleCountID, &m.ScanSessionID,
			&m.MovementKind, &m.CaptureMethod, &m.QtyDelta, &m.QtyBefore, &m.QtyAfter,
			&m.UnitCost, &m.UnitSalePrice, &m.Currency, &m.Reason,
			&m.ActorUserID, &m.IntegrationTokenID, &m.OperationID, &m.OccurredAt, &m.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListAllRestockOrders returns all restock orders scoped by workspaceID ordered deterministically.
func (r *PostgresRepository) ListAllRestockOrders(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.RestockOrder, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, supplier_id, status, blind_receiving, notes,
		       ordered_at, received_at, created_by_user_id, created_at, updated_at, version
		FROM magatzem.restock_orders
		WHERE workspace_id = $1
		ORDER BY id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.RestockOrder{}
	for rows.Next() {
		var o invdomain.RestockOrder
		if err := rows.Scan(
			&o.ID, &o.WorkspaceID, &o.SupplierID, &o.Status, &o.BlindReceiving, &o.Notes,
			&o.OrderedAt, &o.ReceivedAt, &o.CreatedByUserID, &o.CreatedAt, &o.UpdatedAt, &o.Version,
		); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ListAllRestockOrderItems returns all restock order lines scoped by workspaceID ordered deterministically.
func (r *PostgresRepository) ListAllRestockOrderItems(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.RestockOrderItem, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, order_id, item_id, destination_location_id,
		       requested_qty, counted_qty, received_qty, discrepancy_qty,
		       unit_cost::text, currency, batch_code, expires_at::text
		FROM magatzem.restock_order_items
		WHERE workspace_id = $1
		ORDER BY order_id ASC, item_id ASC, id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.RestockOrderItem{}
	for rows.Next() {
		var it invdomain.RestockOrderItem
		if err := rows.Scan(
			&it.ID, &it.WorkspaceID, &it.OrderID, &it.ItemID, &it.DestinationLocationID,
			&it.RequestedQty, &it.CountedQty, &it.ReceivedQty, &it.DiscrepancyQty,
			&it.UnitCost, &it.Currency, &it.BatchCode, &it.ExpiresAt,
		); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListAllCycleCounts returns all cycle count headers scoped by workspaceID ordered deterministically.
func (r *PostgresRepository) ListAllCycleCounts(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.CycleCount, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, location_id, abc_scope, status,
		       started_by_user_id, completed_at, created_at, updated_at, version
		FROM magatzem.cycle_counts
		WHERE workspace_id = $1
		ORDER BY id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.CycleCount{}
	for rows.Next() {
		var cc invdomain.CycleCount
		if err := rows.Scan(
			&cc.ID, &cc.WorkspaceID, &cc.LocationID, &cc.ABCScope, &cc.Status,
			&cc.StartedByUserID, &cc.CompletedAt, &cc.CreatedAt, &cc.UpdatedAt, &cc.Version,
		); err != nil {
			return nil, err
		}
		out = append(out, cc)
	}
	return out, rows.Err()
}

// ListAllIncidents returns all incidents scoped by workspaceID ordered deterministically.
func (r *PostgresRepository) ListAllIncidents(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
) ([]invdomain.Incident, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, incident_type, item_id, location_id,
		       restock_order_id, batch_id, scan_session_id, unknown_epc, photo_media_id,
		       notes, status, actor_user_id, resolved_by_user_id, created_at, resolved_at
		FROM magatzem.incidents
		WHERE workspace_id = $1
		ORDER BY created_at DESC, id DESC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []invdomain.Incident{}
	for rows.Next() {
		var inc invdomain.Incident
		if err := rows.Scan(
			&inc.ID, &inc.WorkspaceID, &inc.IncidentType, &inc.ItemID, &inc.LocationID,
			&inc.RestockOrderID, &inc.BatchID, &inc.ScanSessionID, &inc.UnknownEPC, &inc.PhotoMediaID,
			&inc.Notes, &inc.Status, &inc.ActorUserID, &inc.ResolvedByUserID, &inc.CreatedAt, &inc.ResolvedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, inc)
	}
	return out, rows.Err()
}
