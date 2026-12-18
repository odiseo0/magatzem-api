package repository

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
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
