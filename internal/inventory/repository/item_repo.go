package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// ItemFilter scopes item catalog queries inside a workspace.
type ItemFilter struct {
	Query       string
	ItemKind    *domain.ItemKind
	Category    string
	Status      *domain.RecordStatus
	LocationID  *uuid.UUID
	AlertStatus *domain.ItemAlertStatus
}

// BatchFilter scopes batch queries for an item.
type BatchFilter struct {
	LocationID *uuid.UUID
	Status     *domain.BatchStatus
}

const itemColumnsAliased = `i.id, i.workspace_id, i.sku, i.barcode, i.qr_token, i.name, i.photo_media_id, i.template_item_code,
	i.item_kind, i.category, i.custom_attributes, i.base_unit, i.pack_size_note,
	i.min_stock, i.par_level, i.safety_stock_days,
	i.ordering_cost::text, i.holding_cost_annual::text,
	i.preferred_supplier_id, i.default_location_id,
	i.asset_status, i.maintenance_notes, i.next_maintenance_date::text,
	i.last_unit_cost::text, i.last_sale_price::text, i.currency,
	i.notes, i.status, i.created_at, i.updated_at, i.version`

const itemColumnsPlain = `id, workspace_id, sku, barcode, qr_token, name, photo_media_id, template_item_code,
	item_kind, category, custom_attributes, base_unit, pack_size_note,
	min_stock, par_level, safety_stock_days,
	ordering_cost::text, holding_cost_annual::text,
	preferred_supplier_id, default_location_id,
	asset_status, maintenance_notes, next_maintenance_date::text,
	last_unit_cost::text, last_sale_price::text, currency,
	notes, status, created_at, updated_at, version`

const itemUOMColumns = `id, workspace_id, item_id, uom_code, uom_label, factor_to_base, barcode, usage_role, created_at, updated_at, version`

const batchColumns = `id, workspace_id, item_id, location_id, batch_code, expires_at::text, qty_remaining, status, quarantine_reason, created_at, updated_at, version`

func scanItem(s rowScanner) (domain.Item, error) {
	var item domain.Item
	var rawAttrs []byte
	err := s.Scan(
		&item.ID,
		&item.WorkspaceID,
		&item.SKU,
		&item.Barcode,
		&item.QRToken,
		&item.Name,
		&item.PhotoMediaID,
		&item.TemplateItemCode,
		&item.ItemKind,
		&item.Category,
		&rawAttrs,
		&item.BaseUnit,
		&item.PackSizeNote,
		&item.MinStock,
		&item.ParLevel,
		&item.SafetyStockDays,
		&item.OrderingCost,
		&item.HoldingCostAnnual,
		&item.PreferredSupplierID,
		&item.DefaultLocationID,
		&item.AssetStatus,
		&item.MaintenanceNotes,
		&item.NextMaintenanceDate,
		&item.LastUnitCost,
		&item.LastSalePrice,
		&item.Currency,
		&item.Notes,
		&item.Status,
		&item.CreatedAt,
		&item.UpdatedAt,
		&item.Version,
	)
	if err != nil {
		return domain.Item{}, err
	}
	if len(rawAttrs) > 0 {
		if err := json.Unmarshal(rawAttrs, &item.CustomAttributes); err != nil {
			return domain.Item{}, fmt.Errorf("unmarshal custom_attributes: %w", err)
		}
	}
	if item.CustomAttributes == nil {
		item.CustomAttributes = map[string]any{}
	}
	return item, nil
}

func scanItemSummary(s rowScanner) (domain.ItemSummary, error) {
	var summary domain.ItemSummary
	var rawAttrs []byte
	var totalQty int64
	err := s.Scan(
		&summary.ID,
		&summary.WorkspaceID,
		&summary.SKU,
		&summary.Barcode,
		&summary.QRToken,
		&summary.Name,
		&summary.PhotoMediaID,
		&summary.TemplateItemCode,
		&summary.ItemKind,
		&summary.Category,
		&rawAttrs,
		&summary.BaseUnit,
		&summary.PackSizeNote,
		&summary.MinStock,
		&summary.ParLevel,
		&summary.SafetyStockDays,
		&summary.OrderingCost,
		&summary.HoldingCostAnnual,
		&summary.PreferredSupplierID,
		&summary.DefaultLocationID,
		&summary.AssetStatus,
		&summary.MaintenanceNotes,
		&summary.NextMaintenanceDate,
		&summary.LastUnitCost,
		&summary.LastSalePrice,
		&summary.Currency,
		&summary.Notes,
		&summary.Status,
		&summary.CreatedAt,
		&summary.UpdatedAt,
		&summary.Version,
		&totalQty,
	)
	if err != nil {
		return domain.ItemSummary{}, err
	}
	if len(rawAttrs) > 0 {
		if err := json.Unmarshal(rawAttrs, &summary.CustomAttributes); err != nil {
			return domain.ItemSummary{}, fmt.Errorf("unmarshal custom_attributes: %w", err)
		}
	}
	if summary.CustomAttributes == nil {
		summary.CustomAttributes = map[string]any{}
	}
	summary.TotalQtyOnHand = int(totalQty)
	summary.AlertStatus = domain.ComputeAlertStatus(summary.TotalQtyOnHand, summary.MinStock)
	return summary, nil
}

func scanItemUOM(s rowScanner) (domain.ItemUOM, error) {
	var u domain.ItemUOM
	err := s.Scan(
		&u.ID,
		&u.WorkspaceID,
		&u.ItemID,
		&u.UOMCode,
		&u.UOMLabel,
		&u.FactorToBase,
		&u.Barcode,
		&u.UsageRole,
		&u.CreatedAt,
		&u.UpdatedAt,
		&u.Version,
	)
	return u, err
}

func scanBatch(s rowScanner) (domain.Batch, error) {
	var b domain.Batch
	err := s.Scan(
		&b.ID,
		&b.WorkspaceID,
		&b.ItemID,
		&b.LocationID,
		&b.BatchCode,
		&b.ExpiresAt,
		&b.QtyRemaining,
		&b.Status,
		&b.QuarantineReason,
		&b.CreatedAt,
		&b.UpdatedAt,
		&b.Version,
	)
	return b, err
}

// ListItems lists paginated catalog items with aggregated stock and alert status.
func (r *PostgresRepository) ListItems(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	filter ItemFilter,
	limit, offset int,
) ([]domain.ItemSummary, int, error) {
	conds := []string{"i.workspace_id = $1"}
	args := []any{workspaceID}

	if filter.Query != "" {
		args = append(args, escapeILIKEPattern(filter.Query))
		p := fmt.Sprintf("$%d", len(args))
		conds = append(conds, fmt.Sprintf(`(
			i.name ILIKE %s ESCAPE '\'
			OR COALESCE(i.sku, '') ILIKE %s ESCAPE '\'
			OR COALESCE(i.barcode, '') ILIKE %s ESCAPE '\'
			OR i.category ILIKE %s ESCAPE '\'
			OR EXISTS (
				SELECT 1 FROM magatzem.item_uoms u
				WHERE u.workspace_id = i.workspace_id
				  AND u.item_id = i.id
				  AND COALESCE(u.barcode, '') ILIKE %s ESCAPE '\'
			)
		)`, p, p, p, p, p))
	}
	if filter.ItemKind != nil {
		args = append(args, string(*filter.ItemKind))
		conds = append(conds, fmt.Sprintf("i.item_kind = $%d", len(args)))
	}
	if filter.Category != "" {
		args = append(args, filter.Category)
		conds = append(conds, fmt.Sprintf("lower(btrim(i.category)) = lower(btrim($%d))", len(args)))
	}
	if filter.Status != nil {
		args = append(args, string(*filter.Status))
		conds = append(conds, fmt.Sprintf("i.status = $%d", len(args)))
	}
	if filter.LocationID != nil {
		args = append(args, *filter.LocationID)
		p := fmt.Sprintf("$%d", len(args))
		conds = append(conds, fmt.Sprintf(`(
			i.default_location_id = %s
			OR EXISTS (
				SELECT 1 FROM magatzem.stock_balances sb
				WHERE sb.workspace_id = i.workspace_id
				  AND sb.item_id = i.id
				  AND sb.location_id = %s
				  AND sb.qty_on_hand > 0
			)
		)`, p, p))
	}
	if filter.AlertStatus != nil {
		switch *filter.AlertStatus {
		case domain.ItemAlertOutOfStock:
			conds = append(conds, "COALESCE(b.total_qty, 0) <= 0")
		case domain.ItemAlertLowStock:
			conds = append(conds, "COALESCE(b.total_qty, 0) > 0 AND COALESCE(b.total_qty, 0) <= i.min_stock")
		case domain.ItemAlertOK:
			conds = append(conds, "COALESCE(b.total_qty, 0) > 0 AND COALESCE(b.total_qty, 0) > i.min_stock")
		}
	}

	where := strings.Join(conds, " AND ")
	fromClause := `
		FROM magatzem.items i
		LEFT JOIN (
			SELECT item_id, COALESCE(SUM(qty_on_hand), 0)::bigint AS total_qty
			FROM magatzem.stock_balances
			WHERE workspace_id = $1
			GROUP BY item_id
		) b ON b.item_id = i.id
		WHERE ` + where

	var total int
	if err := q.QueryRow(ctx, "SELECT COUNT(*) "+fromClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, limit, offset)
	query := fmt.Sprintf(
		"SELECT "+itemColumnsAliased+", COALESCE(b.total_qty, 0)::bigint AS total_qty "+fromClause+
			" ORDER BY lower(btrim(i.name)) ASC, i.id ASC LIMIT $%d OFFSET $%d",
		len(args)-1, len(args),
	)

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var items []domain.ItemSummary
	for rows.Next() {
		it, err := scanItemSummary(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if items == nil {
		items = []domain.ItemSummary{}
	}
	return items, total, nil
}

// GetItemByID returns an item within workspaceID.
func (r *PostgresRepository) GetItemByID(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) (domain.Item, error) {
	row := q.QueryRow(ctx, `
		SELECT `+itemColumnsPlain+`
		FROM magatzem.items
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, itemID)
	return scanItem(row)
}

// GetItemForShare locks an item row in SHARE mode to block concurrent item_kind/status mutations
// during Kardex movements without blocking parallel movements on the same item.
func (r *PostgresRepository) GetItemForShare(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) (domain.Item, error) {
	row := q.QueryRow(ctx, `
		SELECT `+itemColumnsPlain+`
		FROM magatzem.items
		WHERE workspace_id = $1 AND id = $2
		FOR SHARE
	`, workspaceID, itemID)
	return scanItem(row)
}

// GetItemForUpdate locks and returns an item within workspaceID.
func (r *PostgresRepository) GetItemForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) (domain.Item, error) {
	row := q.QueryRow(ctx, `
		SELECT `+itemColumnsPlain+`
		FROM magatzem.items
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, itemID)
	return scanItem(row)
}

// LookupItemByQRToken resolves an active item within workspaceID by qr_token.
func (r *PostgresRepository) LookupItemByQRToken(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	qrToken string,
) (domain.Item, error) {
	row := q.QueryRow(ctx, `
		SELECT `+itemColumnsPlain+`
		FROM magatzem.items
		WHERE workspace_id = $1 AND status = 'active' AND qr_token = $2
	`, workspaceID, qrToken)
	return scanItem(row)
}

// LookupItemByBarcode resolves an active item by items.barcode or item_uoms.barcode.
func (r *PostgresRepository) LookupItemByBarcode(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	barcode string,
) (domain.ItemLookupResult, error) {
	item, err := scanItem(q.QueryRow(ctx, `
		SELECT `+itemColumnsPlain+`
		FROM magatzem.items
		WHERE workspace_id = $1 AND status = 'active' AND barcode = $2
	`, workspaceID, barcode))
	if err == nil {
		return domain.ItemLookupResult{
			Item:         item,
			MatchedBy:    domain.ItemLookupMatchItemBarcode,
			FactorToBase: 1,
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.ItemLookupResult{}, err
	}

	row := q.QueryRow(ctx, `
		SELECT `+itemColumnsAliased+`,
		       u.id, u.workspace_id, u.item_id, u.uom_code, u.uom_label, u.factor_to_base,
		       u.barcode, u.usage_role, u.created_at, u.updated_at, u.version
		FROM magatzem.item_uoms u
		JOIN magatzem.items i ON i.workspace_id = u.workspace_id AND i.id = u.item_id
		WHERE u.workspace_id = $1 AND u.barcode = $2 AND i.status = 'active'
	`, workspaceID, barcode)

	var matchedItem domain.Item
	var rawAttrs []byte
	var uom domain.ItemUOM
	if err := row.Scan(
		&matchedItem.ID,
		&matchedItem.WorkspaceID,
		&matchedItem.SKU,
		&matchedItem.Barcode,
		&matchedItem.QRToken,
		&matchedItem.Name,
		&matchedItem.PhotoMediaID,
		&matchedItem.TemplateItemCode,
		&matchedItem.ItemKind,
		&matchedItem.Category,
		&rawAttrs,
		&matchedItem.BaseUnit,
		&matchedItem.PackSizeNote,
		&matchedItem.MinStock,
		&matchedItem.ParLevel,
		&matchedItem.SafetyStockDays,
		&matchedItem.OrderingCost,
		&matchedItem.HoldingCostAnnual,
		&matchedItem.PreferredSupplierID,
		&matchedItem.DefaultLocationID,
		&matchedItem.AssetStatus,
		&matchedItem.MaintenanceNotes,
		&matchedItem.NextMaintenanceDate,
		&matchedItem.LastUnitCost,
		&matchedItem.LastSalePrice,
		&matchedItem.Currency,
		&matchedItem.Notes,
		&matchedItem.Status,
		&matchedItem.CreatedAt,
		&matchedItem.UpdatedAt,
		&matchedItem.Version,
		&uom.ID,
		&uom.WorkspaceID,
		&uom.ItemID,
		&uom.UOMCode,
		&uom.UOMLabel,
		&uom.FactorToBase,
		&uom.Barcode,
		&uom.UsageRole,
		&uom.CreatedAt,
		&uom.UpdatedAt,
		&uom.Version,
	); err != nil {
		return domain.ItemLookupResult{}, err
	}
	if len(rawAttrs) > 0 {
		if err := json.Unmarshal(rawAttrs, &matchedItem.CustomAttributes); err != nil {
			return domain.ItemLookupResult{}, fmt.Errorf("unmarshal custom_attributes: %w", err)
		}
	}
	if matchedItem.CustomAttributes == nil {
		matchedItem.CustomAttributes = map[string]any{}
	}
	return domain.ItemLookupResult{
		Item:         matchedItem,
		MatchedBy:    domain.ItemLookupMatchUOMBarcode,
		MatchedUOM:   &uom,
		FactorToBase: uom.FactorToBase,
	}, nil
}

// ListItemUOMs returns all Multi-UOM conversions for itemID ordered deterministically.
func (r *PostgresRepository) ListItemUOMs(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) ([]domain.ItemUOM, error) {
	return r.listItemUOMs(ctx, q, workspaceID, itemID, false)
}

// ListItemUOMsForUpdate locks and returns all Multi-UOM conversions for itemID.
func (r *PostgresRepository) ListItemUOMsForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) ([]domain.ItemUOM, error) {
	return r.listItemUOMs(ctx, q, workspaceID, itemID, true)
}

func (r *PostgresRepository) listItemUOMs(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
	forUpdate bool,
) ([]domain.ItemUOM, error) {
	query := `
		SELECT ` + itemUOMColumns + `
		FROM magatzem.item_uoms
		WHERE workspace_id = $1 AND item_id = $2
		ORDER BY factor_to_base ASC, lower(btrim(uom_code)) ASC, id ASC`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	rows, err := q.Query(ctx, query, workspaceID, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var uoms []domain.ItemUOM
	for rows.Next() {
		u, err := scanItemUOM(rows)
		if err != nil {
			return nil, err
		}
		uoms = append(uoms, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if uoms == nil {
		uoms = []domain.ItemUOM{}
	}
	return uoms, nil
}

// ListItemStockBalances returns stock balances for itemID ordered by location_id ASC.
func (r *PostgresRepository) ListItemStockBalances(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) ([]domain.StockBalance, error) {
	rows, err := q.Query(ctx, `
		SELECT workspace_id, item_id, location_id, qty_on_hand, updated_at
		FROM magatzem.stock_balances
		WHERE workspace_id = $1 AND item_id = $2
		ORDER BY location_id ASC
	`, workspaceID, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var balances []domain.StockBalance
	for rows.Next() {
		var sb domain.StockBalance
		if err := rows.Scan(&sb.WorkspaceID, &sb.ItemID, &sb.LocationID, &sb.QtyOnHand, &sb.UpdatedAt); err != nil {
			return nil, err
		}
		balances = append(balances, sb)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if balances == nil {
		balances = []domain.StockBalance{}
	}
	return balances, nil
}

// ListItemBatches returns FEFO-ordered batches for itemID, optionally filtered and paginated.
func (r *PostgresRepository) ListItemBatches(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
	filter BatchFilter,
	paginate bool,
	limit, offset int,
) ([]domain.Batch, int, error) {
	conds := []string{"workspace_id = $1", "item_id = $2"}
	args := []any{workspaceID, itemID}

	if filter.LocationID != nil {
		args = append(args, *filter.LocationID)
		conds = append(conds, fmt.Sprintf("location_id = $%d", len(args)))
	}
	if filter.Status != nil {
		args = append(args, string(*filter.Status))
		conds = append(conds, fmt.Sprintf("status = $%d", len(args)))
	}
	where := strings.Join(conds, " AND ")

	var total int
	if paginate {
		if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM magatzem.batches WHERE "+where, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}

	query := "SELECT " + batchColumns + " FROM magatzem.batches WHERE " + where + " ORDER BY expires_at ASC, id ASC"
	if paginate {
		args = append(args, limit, offset)
		query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var batches []domain.Batch
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, 0, err
		}
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if batches == nil {
		batches = []domain.Batch{}
	}
	if !paginate {
		total = len(batches)
	}
	return batches, total, nil
}

// ListItemRFIDTags returns RFID tags associated with itemID inside workspaceID.
func (r *PostgresRepository) ListItemRFIDTags(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) ([]domain.RFIDTagSummary, error) {
	rows, err := q.Query(ctx, `
		SELECT id, epc, tid, tag_type, target_type, item_uom_id, batch_id, location_id, status, assigned_at, last_seen_at
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1 AND item_id = $2
		ORDER BY assigned_at DESC, id ASC
	`, workspaceID, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tags []domain.RFIDTagSummary
	for rows.Next() {
		var tag domain.RFIDTagSummary
		if err := rows.Scan(
			&tag.ID,
			&tag.EPC,
			&tag.TID,
			&tag.TagType,
			&tag.TargetType,
			&tag.ItemUOMID,
			&tag.BatchID,
			&tag.LocationID,
			&tag.Status,
			&tag.AssignedAt,
			&tag.LastSeenAt,
		); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if tags == nil {
		tags = []domain.RFIDTagSummary{}
	}
	return tags, nil
}

// CheckMediaReady verifies that mediaID exists in workspaceID with status = 'ready'
// and (when purposes is non-empty) purpose in purposes.
func (r *PostgresRepository) CheckMediaReady(
	ctx context.Context,
	q db.DBTX,
	workspaceID, mediaID uuid.UUID,
	purposes ...string,
) (bool, error) {
	if purposes == nil {
		purposes = []string{}
	}
	var ready bool
	err := q.QueryRow(ctx, `
		SELECT status = 'ready'
		   AND (COALESCE(cardinality($3::text[]), 0) = 0 OR purpose = ANY($3::text[]))
		FROM magatzem.media_assets
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, mediaID, purposes).Scan(&ready)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return ready, nil
}

// HasItemBatchesOrMovements reports whether itemID has recorded batches or inventory movements.
func (r *PostgresRepository) HasItemBatchesOrMovements(
	ctx context.Context,
	q db.DBTX,
	workspaceID, itemID uuid.UUID,
) (bool, error) {
	var has bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM magatzem.batches WHERE workspace_id = $1 AND item_id = $2
		) OR EXISTS (
			SELECT 1 FROM magatzem.inventory_movements WHERE workspace_id = $1 AND item_id = $2
		)
	`, workspaceID, itemID).Scan(&has)
	return has, err
}

// InsertItem inserts a validated item inside the caller's transaction.
func (r *PostgresRepository) InsertItem(
	ctx context.Context,
	q db.DBTX,
	item domain.Item,
	now time.Time,
) (domain.Item, error) {
	attrsJSON, err := json.Marshal(item.CustomAttributes)
	if err != nil {
		return domain.Item{}, fmt.Errorf("marshal customAttributes: %w", err)
	}
	var assetStatus *string
	if item.AssetStatus != nil {
		s := string(*item.AssetStatus)
		assetStatus = &s
	}

	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.items (
			id, workspace_id, sku, barcode, qr_token, name, photo_media_id, template_item_code,
			item_kind, category, custom_attributes, base_unit, pack_size_note,
			min_stock, par_level, safety_stock_days,
			ordering_cost, holding_cost_annual, preferred_supplier_id, default_location_id,
			asset_status, maintenance_notes, next_maintenance_date,
			last_unit_cost, last_sale_price, currency,
			notes, status, created_at, updated_at, version
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8,
			$9, $10, $11::jsonb, $12, $13,
			$14, $15, $16,
			$17::numeric(12,2), $18::numeric(12,2), $19, $20,
			$21, $22, $23::date,
			$24::numeric(12,2), $25::numeric(12,2), $26,
			$27, $28, $29, $29, 1
		)
		RETURNING `+itemColumnsPlain,
		item.ID, item.WorkspaceID, item.SKU, item.Barcode, item.QRToken, item.Name, item.PhotoMediaID, item.TemplateItemCode,
		string(item.ItemKind), item.Category, string(attrsJSON), string(item.BaseUnit), item.PackSizeNote,
		item.MinStock, item.ParLevel, item.SafetyStockDays,
		item.OrderingCost, item.HoldingCostAnnual, item.PreferredSupplierID, item.DefaultLocationID,
		assetStatus, item.MaintenanceNotes, item.NextMaintenanceDate,
		item.LastUnitCost, item.LastSalePrice, item.Currency,
		item.Notes, string(item.Status), now,
	)
	created, err := scanItem(row)
	if err != nil {
		return domain.Item{}, classifyPgError(err)
	}
	return created, nil
}

// UpdateItem updates a locked item row, incrementing version and advancing updated_at.
func (r *PostgresRepository) UpdateItem(
	ctx context.Context,
	q db.DBTX,
	item domain.Item,
	now time.Time,
) (domain.Item, error) {
	attrsJSON, err := json.Marshal(item.CustomAttributes)
	if err != nil {
		return domain.Item{}, fmt.Errorf("marshal customAttributes: %w", err)
	}
	var assetStatus *string
	if item.AssetStatus != nil {
		s := string(*item.AssetStatus)
		assetStatus = &s
	}

	row := q.QueryRow(ctx, `
		UPDATE magatzem.items
		SET sku = $3,
		    barcode = $4,
		    qr_token = $5,
		    name = $6,
		    photo_media_id = $7,
		    template_item_code = $8,
		    item_kind = $9,
		    category = $10,
		    custom_attributes = $11::jsonb,
		    base_unit = $12,
		    pack_size_note = $13,
		    min_stock = $14,
		    par_level = $15,
		    safety_stock_days = $16,
		    ordering_cost = $17::numeric(12,2),
		    holding_cost_annual = $18::numeric(12,2),
		    preferred_supplier_id = $19,
		    default_location_id = $20,
		    asset_status = $21,
		    maintenance_notes = $22,
		    next_maintenance_date = $23::date,
		    last_unit_cost = $24::numeric(12,2),
		    last_sale_price = $25::numeric(12,2),
		    currency = $26,
		    notes = $27,
		    status = $28,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $29::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+itemColumnsPlain,
		item.WorkspaceID, item.ID, item.SKU, item.Barcode, item.QRToken, item.Name, item.PhotoMediaID, item.TemplateItemCode,
		string(item.ItemKind), item.Category, string(attrsJSON), string(item.BaseUnit), item.PackSizeNote,
		item.MinStock, item.ParLevel, item.SafetyStockDays,
		item.OrderingCost, item.HoldingCostAnnual, item.PreferredSupplierID, item.DefaultLocationID,
		assetStatus, item.MaintenanceNotes, item.NextMaintenanceDate,
		item.LastUnitCost, item.LastSalePrice, item.Currency,
		item.Notes, string(item.Status), now,
	)
	updated, err := scanItem(row)
	if err != nil {
		return domain.Item{}, classifyPgError(err)
	}
	return updated, nil
}

// InsertItemUOM inserts a validated Multi-UOM conversion inside the caller's transaction.
func (r *PostgresRepository) InsertItemUOM(
	ctx context.Context,
	q db.DBTX,
	uom domain.ItemUOM,
	now time.Time,
) (domain.ItemUOM, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.item_uoms (
			id, workspace_id, item_id, uom_code, uom_label, factor_to_base, barcode, usage_role, created_at, updated_at, version
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, 1)
		RETURNING `+itemUOMColumns,
		uom.ID, uom.WorkspaceID, uom.ItemID, uom.UOMCode, uom.UOMLabel, uom.FactorToBase, uom.Barcode, string(uom.UsageRole), now,
	)
	created, err := scanItemUOM(row)
	if err != nil {
		return domain.ItemUOM{}, classifyPgError(err)
	}
	return created, nil
}

// UpdateItemUOM updates an existing Multi-UOM conversion inside the caller's transaction.
func (r *PostgresRepository) UpdateItemUOM(
	ctx context.Context,
	q db.DBTX,
	uom domain.ItemUOM,
	now time.Time,
) (domain.ItemUOM, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.item_uoms
		SET uom_code = $3,
		    uom_label = $4,
		    factor_to_base = $5,
		    barcode = $6,
		    usage_role = $7,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $8::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+itemUOMColumns,
		uom.WorkspaceID, uom.ID, uom.UOMCode, uom.UOMLabel, uom.FactorToBase, uom.Barcode, string(uom.UsageRole), now,
	)
	updated, err := scanItemUOM(row)
	if err != nil {
		return domain.ItemUOM{}, classifyPgError(err)
	}
	return updated, nil
}

// ClearItemUOMUniqueKeys temporarily clears uom_code and barcode on a locked UOM row
// so swap-style Multi-UOM updates inside a single transaction do not hit transient 23505 collisions.
func (r *PostgresRepository) ClearItemUOMUniqueKeys(
	ctx context.Context,
	q db.DBTX,
	workspaceID, uomID uuid.UUID,
) error {
	_, err := q.Exec(ctx, `
		UPDATE magatzem.item_uoms
		SET uom_code = '__tmp_' || id::text,
		    barcode = NULL
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, uomID)
	return err
}

// DeleteItemUOM deletes a Multi-UOM conversion inside the caller's transaction.
func (r *PostgresRepository) DeleteItemUOM(
	ctx context.Context,
	q db.DBTX,
	workspaceID, uomID uuid.UUID,
) error {
	_, err := q.Exec(ctx, `
		DELETE FROM magatzem.item_uoms
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, uomID)
	if err != nil {
		return classifyPgError(err)
	}
	return nil
}
