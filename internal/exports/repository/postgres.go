package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// ExportJob represents a row in magatzem.export_jobs.
type ExportJob struct {
	ID              uuid.UUID         `json:"id"`
	WorkspaceID     uuid.UUID         `json:"workspaceId"`
	ReportKind      domain.ReportKind `json:"reportKind"`
	Format          domain.ExportFormat `json:"format"`
	ParamsJSON      json.RawMessage   `json:"params"`
	Status          domain.JobStatus  `json:"status"`
	ResultMediaID   *uuid.UUID        `json:"resultMediaId,omitempty"`
	RowCount        int               `json:"rowCount"`
	ErrorMessage    *string           `json:"errorMessage,omitempty"`
	CreatedByUserID uuid.UUID         `json:"createdByUserId"`
	StartedAt       *time.Time        `json:"startedAt,omitempty"`
	FinishedAt      *time.Time        `json:"finishedAt,omitempty"`
	ExpiresAt       *time.Time        `json:"expiresAt,omitempty"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// PostgresRepository implements export_jobs persistence and read-only report queries.
type PostgresRepository struct{}

// NewPostgresRepository constructs an exports PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

const exportJobColumns = `id, workspace_id, report_kind, format, params_json, status,
	result_media_id, row_count, error_message, created_by_user_id,
	started_at, finished_at, expires_at, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanExportJob(s rowScanner) (ExportJob, error) {
	var j ExportJob
	err := s.Scan(
		&j.ID,
		&j.WorkspaceID,
		&j.ReportKind,
		&j.Format,
		&j.ParamsJSON,
		&j.Status,
		&j.ResultMediaID,
		&j.RowCount,
		&j.ErrorMessage,
		&j.CreatedByUserID,
		&j.StartedAt,
		&j.FinishedAt,
		&j.ExpiresAt,
		&j.CreatedAt,
		&j.UpdatedAt,
	)
	return j, err
}

// InsertJob inserts a queued export_jobs record inside the caller's transaction.
func (r *PostgresRepository) InsertJob(ctx context.Context, q db.DBTX, job ExportJob) (ExportJob, error) {
	params := job.ParamsJSON
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.export_jobs (
			id, workspace_id, report_kind, format, params_json, status,
			created_by_user_id, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, 'queued', $6, $7, $7)
		RETURNING `+exportJobColumns,
		job.ID,
		job.WorkspaceID,
		string(job.ReportKind),
		string(job.Format),
		[]byte(params),
		job.CreatedByUserID,
		job.CreatedAt,
	)
	return scanExportJob(row)
}

// GetJobByID loads an export job strictly scoped to workspaceID.
func (r *PostgresRepository) GetJobByID(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID) (ExportJob, error) {
	row := q.QueryRow(ctx, `
		SELECT `+exportJobColumns+`
		FROM magatzem.export_jobs
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, jobID)
	return scanExportJob(row)
}

// ClaimNextQueuedJob claims the oldest queued export job using FOR UPDATE SKIP LOCKED.
// Source: https://www.postgresql.org/docs/16/sql-select.html#SQL-FOR-UPDATE-SHARE
func (r *PostgresRepository) ClaimNextQueuedJob(ctx context.Context, q db.DBTX, claimedAt time.Time) (ExportJob, bool, error) {
	row := q.QueryRow(ctx, `
		WITH next_job AS (
			SELECT id
			FROM magatzem.export_jobs
			WHERE status = 'queued'
			ORDER BY created_at ASC, id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE magatzem.export_jobs ej
		SET status = 'running',
		    started_at = $1,
		    updated_at = GREATEST(ej.updated_at, $1::timestamptz)
		FROM next_job
		WHERE ej.id = next_job.id
		RETURNING `+`ej.id, ej.workspace_id, ej.report_kind, ej.format, ej.params_json, ej.status,
			ej.result_media_id, ej.row_count, ej.error_message, ej.created_by_user_id,
			ej.started_at, ej.finished_at, ej.expires_at, ej.created_at, ej.updated_at`,
		claimedAt,
	)
	job, err := scanExportJob(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ExportJob{}, false, nil
		}
		return ExportJob{}, false, err
	}
	return job, true, nil
}

// RecoverStuckRunningJobs requeues export jobs left in 'running' state after a process crash.
func (r *PostgresRepository) RecoverStuckRunningJobs(ctx context.Context, q db.DBTX, now time.Time) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE magatzem.export_jobs
		SET status = 'queued',
		    started_at = NULL,
		    updated_at = GREATEST(updated_at, $1::timestamptz)
		WHERE status = 'running'
	`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// MarkCompleted transitions a running export job to completed with its generated media asset.
func (r *PostgresRepository) MarkCompleted(
	ctx context.Context,
	q db.DBTX,
	workspaceID, jobID, resultMediaID uuid.UUID,
	rowCount int,
	finishedAt, expiresAt time.Time,
) (ExportJob, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.export_jobs
		SET status = 'completed',
		    result_media_id = $3,
		    row_count = $4,
		    error_message = NULL,
		    finished_at = $5,
		    expires_at = $6,
		    updated_at = GREATEST(updated_at, $5::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+exportJobColumns,
		workspaceID, jobID, resultMediaID, rowCount, finishedAt, expiresAt,
	)
	return scanExportJob(row)
}

// MarkFailed transitions an export job to failed with a sanitized error message.
func (r *PostgresRepository) MarkFailed(
	ctx context.Context,
	q db.DBTX,
	workspaceID, jobID uuid.UUID,
	errMsg string,
	finishedAt time.Time,
) (ExportJob, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.export_jobs
		SET status = 'failed',
		    error_message = $3,
		    finished_at = $4,
		    updated_at = GREATEST(updated_at, $4::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+exportJobColumns,
		workspaceID, jobID, errMsg, finishedAt,
	)
	return scanExportJob(row)
}

// RestockOrderRecord holds read-only restock order data for PDF export.
type RestockOrderRecord struct {
	OrderID        uuid.UUID
	Status         string
	BlindReceiving bool
	Notes          *string
	OrderedAt      *time.Time
	CreatedAt      time.Time
	SupplierName   string
	SupplierPhone  string
	SupplierEmail  string
	Items          []RestockOrderItemRecord
}

// RestockOrderItemRecord holds one restock order line.
type RestockOrderItemRecord struct {
	SKU          string
	ItemName     string
	LocationName string
	RequestedQty int
	ReceivedQty  int
	UnitCost     *string
	Currency     *string
}

// GetRestockOrderForPDF loads a workspace-scoped restock order and its lines.
func (r *PostgresRepository) GetRestockOrderForPDF(ctx context.Context, q db.DBTX, workspaceID, orderID uuid.UUID) (RestockOrderRecord, error) {
	var rec RestockOrderRecord
	var supName, supPhoneCode, supPhone, supEmail *string
	err := q.QueryRow(ctx, `
		SELECT ro.id, ro.status, ro.blind_receiving, ro.notes, ro.ordered_at, ro.created_at,
		       s.name, s.phone_code, s.phone, s.email
		FROM magatzem.restock_orders ro
		LEFT JOIN magatzem.suppliers s
		       ON s.workspace_id = ro.workspace_id AND s.id = ro.supplier_id
		WHERE ro.workspace_id = $1 AND ro.id = $2
	`, workspaceID, orderID).Scan(
		&rec.OrderID, &rec.Status, &rec.BlindReceiving, &rec.Notes, &rec.OrderedAt, &rec.CreatedAt,
		&supName, &supPhoneCode, &supPhone, &supEmail,
	)
	if err != nil {
		return RestockOrderRecord{}, err
	}
	if supName != nil {
		rec.SupplierName = *supName
	} else {
		rec.SupplierName = "Sin proveedor asignado"
	}
	if supPhone != nil {
		if supPhoneCode != nil && *supPhoneCode != "" {
			rec.SupplierPhone = *supPhoneCode + " " + *supPhone
		} else {
			rec.SupplierPhone = *supPhone
		}
	}
	if supEmail != nil {
		rec.SupplierEmail = *supEmail
	}

	rows, err := q.Query(ctx, `
		SELECT COALESCE(i.sku, i.qr_token), i.name, COALESCE(l.name || ' (' || l.code || ')', 'Sin destino'),
		       roi.requested_qty, roi.received_qty, roi.unit_cost::text, roi.currency
		FROM magatzem.restock_order_items roi
		JOIN magatzem.items i
		  ON i.workspace_id = roi.workspace_id AND i.id = roi.item_id
		LEFT JOIN magatzem.locations l
		       ON l.workspace_id = roi.workspace_id AND l.id = roi.destination_location_id
		WHERE roi.workspace_id = $1 AND roi.order_id = $2
		ORDER BY i.name ASC, roi.id ASC
	`, workspaceID, orderID)
	if err != nil {
		return RestockOrderRecord{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var ln RestockOrderItemRecord
		if err := rows.Scan(&ln.SKU, &ln.ItemName, &ln.LocationName, &ln.RequestedQty, &ln.ReceivedQty, &ln.UnitCost, &ln.Currency); err != nil {
			return RestockOrderRecord{}, err
		}
		rec.Items = append(rec.Items, ln)
	}
	return rec, rows.Err()
}

// CycleCountRecord holds read-only cycle count data for PDF export.
type CycleCountRecord struct {
	CycleCountID uuid.UUID
	Status       string
	ABCScope     string
	LocationName string
	CompletedAt  *time.Time
	CreatedAt    time.Time
	Lines        []CycleCountLineRecord
}

// CycleCountLineRecord holds one cycle count line.
type CycleCountLineRecord struct {
	SKU          string
	ItemName     string
	LocationCode string
	SystemQty    int
	CountedQty   int
	Delta        int
	Resolution   string
}

// GetCycleCountForPDF loads a workspace-scoped cycle count and its lines.
func (r *PostgresRepository) GetCycleCountForPDF(ctx context.Context, q db.DBTX, workspaceID, cycleCountID uuid.UUID) (CycleCountRecord, error) {
	var rec CycleCountRecord
	var locName *string
	err := q.QueryRow(ctx, `
		SELECT cc.id, cc.status, cc.abc_scope, cc.completed_at, cc.created_at,
		       COALESCE(l.name || ' (' || l.code || ')', 'Todo el almacén')
		FROM magatzem.cycle_counts cc
		LEFT JOIN magatzem.locations l
		       ON l.workspace_id = cc.workspace_id AND l.id = cc.location_id
		WHERE cc.workspace_id = $1 AND cc.id = $2
	`, workspaceID, cycleCountID).Scan(
		&rec.CycleCountID, &rec.Status, &rec.ABCScope, &rec.CompletedAt, &rec.CreatedAt, &locName,
	)
	if err != nil {
		return CycleCountRecord{}, err
	}
	if locName != nil {
		rec.LocationName = *locName
	}

	rows, err := q.Query(ctx, `
		SELECT COALESCE(i.sku, i.qr_token), i.name, l.code,
		       ccl.system_qty_snapshot, ccl.counted_qty, ccl.delta, ccl.resolution
		FROM magatzem.cycle_count_lines ccl
		JOIN magatzem.items i
		  ON i.workspace_id = ccl.workspace_id AND i.id = ccl.item_id
		JOIN magatzem.locations l
		  ON l.workspace_id = ccl.workspace_id AND l.id = ccl.location_id
		WHERE ccl.workspace_id = $1 AND ccl.cycle_count_id = $2
		ORDER BY l.code ASC, i.name ASC
	`, workspaceID, cycleCountID)
	if err != nil {
		return CycleCountRecord{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var ln CycleCountLineRecord
		if err := rows.Scan(&ln.SKU, &ln.ItemName, &ln.LocationCode, &ln.SystemQty, &ln.CountedQty, &ln.Delta, &ln.Resolution); err != nil {
			return CycleCountRecord{}, err
		}
		rec.Lines = append(rec.Lines, ln)
	}
	return rec, rows.Err()
}

// LabelTargetRecord represents a label-ready item or location in the workspace.
type LabelTargetRecord struct {
	Title        string
	Subtitle     string
	CodeText     string
	QRPayload    string
	BarcodeValue string
}

// ListLabelTargets loads workspace-scoped items and locations for label PDF generation.
func (r *PostgresRepository) ListLabelTargets(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, itemIDs, locationIDs []uuid.UUID) ([]LabelTargetRecord, error) {
	out := make([]LabelTargetRecord, 0, len(itemIDs)+len(locationIDs))
	if len(itemIDs) > 0 {
		rows, err := q.Query(ctx, `
			SELECT id, name, category, COALESCE(sku, ''), COALESCE(barcode, ''), qr_token
			FROM magatzem.items
			WHERE workspace_id = $1 AND id = ANY($2::uuid[])
		`, workspaceID, itemIDs)
		if err != nil {
			return nil, fmt.Errorf("query label items: %w", err)
		}
		byID := make(map[uuid.UUID]LabelTargetRecord)
		for rows.Next() {
			var id uuid.UUID
			var name, cat, sku, barcode, qr string
			if err := rows.Scan(&id, &name, &cat, &sku, &barcode, &qr); err != nil {
				rows.Close()
				return nil, err
			}
			codeText := sku
			if codeText == "" {
				codeText = qr
			}
			bcVal := barcode
			if bcVal == "" {
				bcVal = sku
			}
			byID[id] = LabelTargetRecord{
				Title:        name,
				Subtitle:     cat,
				CodeText:     codeText,
				QRPayload:    qr,
				BarcodeValue: bcVal,
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, id := range itemIDs {
			rec, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("%w: item %s not found in workspace", domain.ErrValidation, id)
			}
			out = append(out, rec)
		}
	}

	if len(locationIDs) > 0 {
		rows, err := q.Query(ctx, `
			SELECT id, name, location_type || ' · ' || location_role, code, qr_token
			FROM magatzem.locations
			WHERE workspace_id = $1 AND id = ANY($2::uuid[])
		`, workspaceID, locationIDs)
		if err != nil {
			return nil, fmt.Errorf("query label locations: %w", err)
		}
		byID := make(map[uuid.UUID]LabelTargetRecord)
		for rows.Next() {
			var id uuid.UUID
			var name, sub, code, qr string
			if err := rows.Scan(&id, &name, &sub, &code, &qr); err != nil {
				rows.Close()
				return nil, err
			}
			byID[id] = LabelTargetRecord{
				Title:        name,
				Subtitle:     sub,
				CodeText:     code,
				QRPayload:    qr,
				BarcodeValue: code,
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, id := range locationIDs {
			rec, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("%w: location %s not found in workspace", domain.ErrValidation, id)
			}
			out = append(out, rec)
		}
	}
	return out, nil
}

// InventoryStockRecord holds one stock/batch row for inventory_stock export.
type InventoryStockRecord struct {
	SKU         string
	Barcode     string
	ItemName    string
	ItemKind    string
	Category    string
	BaseUnit    string
	Location    string
	Qty         int
	BatchCode   string
	ExpiresAt   string
	BatchStatus string
	UnitCost    string
	Currency    string
}

// ListInventoryStockRows returns current stock balances and active/quarantined batches in workspaceID.
func (r *PostgresRepository) ListInventoryStockRows(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, limit int) ([]InventoryStockRecord, error) {
	if limit <= 0 {
		limit = 50000
	}
	rows, err := q.Query(ctx, `
		SELECT COALESCE(i.sku, ''), COALESCE(i.barcode, ''), i.name, i.item_kind, i.category, i.base_unit,
		       l.code,
		       COALESCE(b.qty_remaining, sb.qty_on_hand) AS qty,
		       COALESCE(b.batch_code, ''),
		       COALESCE(to_char(b.expires_at, 'YYYY-MM-DD'), ''),
		       COALESCE(b.status, ''),
		       COALESCE(i.last_unit_cost::text, ''),
		       COALESCE(i.currency, '')
		FROM magatzem.stock_balances sb
		JOIN magatzem.items i
		  ON i.workspace_id = sb.workspace_id AND i.id = sb.item_id
		JOIN magatzem.locations l
		  ON l.workspace_id = sb.workspace_id AND l.id = sb.location_id
		LEFT JOIN magatzem.batches b
		       ON b.workspace_id = sb.workspace_id
		      AND b.item_id = sb.item_id
		      AND b.location_id = sb.location_id
		      AND b.status IN ('active', 'quarantined')
		WHERE sb.workspace_id = $1 AND sb.qty_on_hand > 0
		ORDER BY i.name ASC, l.code ASC, b.expires_at ASC NULLS LAST
		LIMIT $2
	`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []InventoryStockRecord
	for rows.Next() {
		var rec InventoryStockRecord
		if err := rows.Scan(
			&rec.SKU, &rec.Barcode, &rec.ItemName, &rec.ItemKind, &rec.Category, &rec.BaseUnit,
			&rec.Location, &rec.Qty, &rec.BatchCode, &rec.ExpiresAt, &rec.BatchStatus,
			&rec.UnitCost, &rec.Currency,
		); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// KardexRecord holds one movement row for kardex_movements export.
type KardexRecord struct {
	OccurredAt    string
	SKU           string
	ItemName      string
	LocationCode  string
	BatchCode     string
	MovementKind  string
	CaptureMethod string
	QtyDelta      int
	QtyBefore     int
	QtyAfter      int
	UnitCost      string
	Currency      string
	Reason        string
}

// ListKardexMovementRows loads workspace-scoped movements filtered optionally by date range.
func (r *PostgresRepository) ListKardexMovementRows(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, from, to *time.Time, limit int) ([]KardexRecord, error) {
	if limit <= 0 {
		limit = 50000
	}
	rows, err := q.Query(ctx, `
		SELECT to_char(m.occurred_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS'),
		       COALESCE(i.sku, ''), i.name, l.code, COALESCE(b.batch_code, ''),
		       m.movement_kind, m.capture_method, m.qty_delta, m.qty_before, m.qty_after,
		       COALESCE(m.unit_cost::text, ''), COALESCE(m.currency, ''), COALESCE(m.reason, '')
		FROM magatzem.inventory_movements m
		JOIN magatzem.items i
		  ON i.workspace_id = m.workspace_id AND i.id = m.item_id
		JOIN magatzem.locations l
		  ON l.workspace_id = m.workspace_id AND l.id = m.location_id
		LEFT JOIN magatzem.batches b
		       ON b.workspace_id = m.workspace_id AND b.id = m.batch_id
		WHERE m.workspace_id = $1
		  AND ($2::timestamptz IS NULL OR m.occurred_at >= $2)
		  AND ($3::timestamptz IS NULL OR m.occurred_at <= $3)
		ORDER BY m.occurred_at DESC, m.id DESC
		LIMIT $4
	`, workspaceID, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []KardexRecord
	for rows.Next() {
		var rec KardexRecord
		if err := rows.Scan(
			&rec.OccurredAt, &rec.SKU, &rec.ItemName, &rec.LocationCode, &rec.BatchCode,
			&rec.MovementKind, &rec.CaptureMethod, &rec.QtyDelta, &rec.QtyBefore, &rec.QtyAfter,
			&rec.UnitCost, &rec.Currency, &rec.Reason,
		); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// CatalogVisualRecord holds one active catalog item with total stock and optional photo media ID.
type CatalogVisualRecord struct {
	SKU          string
	Barcode      string
	Name         string
	Category     string
	ItemKind     string
	BaseUnit     string
	QtyOnHand    int
	UnitPrice    string
	Currency     string
	PhotoMediaID *uuid.UUID
}

// ListCatalogVisualItems loads active items with aggregated stock and optional photoMediaId.
func (r *PostgresRepository) ListCatalogVisualItems(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, limit int) ([]CatalogVisualRecord, error) {
	if limit <= 0 {
		limit = domain.MaxCatalogVisualImages
	}
	rows, err := q.Query(ctx, `
		SELECT COALESCE(i.sku, i.qr_token), COALESCE(i.barcode, ''), i.name, i.category, i.item_kind, i.base_unit,
		       COALESCE(SUM(sb.qty_on_hand), 0)::integer AS qty_on_hand,
		       COALESCE(i.last_sale_price::text, ''), COALESCE(i.currency, ''),
		       i.photo_media_id
		FROM magatzem.items i
		LEFT JOIN magatzem.stock_balances sb
		       ON sb.workspace_id = i.workspace_id AND sb.item_id = i.id
		WHERE i.workspace_id = $1 AND i.status = 'active'
		GROUP BY i.id
		ORDER BY i.name ASC, i.id ASC
		LIMIT $2
	`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CatalogVisualRecord
	for rows.Next() {
		var rec CatalogVisualRecord
		if err := rows.Scan(
			&rec.SKU, &rec.Barcode, &rec.Name, &rec.Category, &rec.ItemKind, &rec.BaseUnit,
			&rec.QtyOnHand, &rec.UnitPrice, &rec.Currency, &rec.PhotoMediaID,
		); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
