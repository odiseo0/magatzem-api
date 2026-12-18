package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/rfid/domain"
)

// PostgresRepository implements RFID tag and external scan session persistence over db.DBTX.
type PostgresRepository struct{}

// NewPostgresRepository creates an RFID PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

const tagColumns = `id, workspace_id, epc, tid, tag_type, target_type,
	item_id, item_uom_id, batch_id, location_id,
	status, assigned_at, last_seen_at, created_at, updated_at, version`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTag(s rowScanner) (domain.RFIDTag, error) {
	var t domain.RFIDTag
	err := s.Scan(
		&t.ID,
		&t.WorkspaceID,
		&t.EPC,
		&t.TID,
		&t.TagType,
		&t.TargetType,
		&t.ItemID,
		&t.ItemUOMID,
		&t.BatchID,
		&t.LocationID,
		&t.Status,
		&t.AssignedAt,
		&t.LastSeenAt,
		&t.CreatedAt,
		&t.UpdatedAt,
		&t.Version,
	)
	return t, err
}

// ResolvedTagInfo bundles an rfid_tags row with resolved UOM pack factor, item_kind, and batch details.
type ResolvedTagInfo struct {
	Tag          domain.RFIDTag
	ItemKind     *string
	ItemStatus   *string
	FactorToBase *int
	BatchCode    *string
	ExpiresAt    *string
}

// StoredOperationReceipt holds a persisted sync_operation_receipts row.
type StoredOperationReceipt struct {
	Action       string
	Status       string
	ErrorCode    *string
	ResponseJSON []byte
}

// ScanSessionRow holds persisted external_scan_sessions metadata.
type ScanSessionRow struct {
	ID                 uuid.UUID
	WorkspaceID        uuid.UUID
	SourceApp          string
	ReaderID           string
	AntennaID          *string
	CaptureMethod      string
	Direction          domain.ScanDirection
	LocationID         uuid.UUID
	TargetLocationID   *uuid.UUID
	RawTagCount        int
	DeduplicatedCount  int
	UnknownTagCount    int
	Status             domain.ScanSessionStatus
	IntegrationTokenID *uuid.UUID
	OperationID        uuid.UUID
	CapturedAt         time.Time
	ProcessedAt        time.Time
}

// ScanEventRow holds a deduplicated external_scan_events record.
type ScanEventRow struct {
	ID          uuid.UUID
	WorkspaceID uuid.UUID
	SessionID   uuid.UUID
	EPC         string
	TID         *string
	RFIDTagID   *uuid.UUID
	RSSI        *int16
	FirstSeenAt time.Time
	LastSeenAt  time.Time
	ReadCount   int
	Resolution  domain.ScanEventResolution
	ErrorCode   *string
}

// InsertTag creates a new rfid_tags record inside the caller's transaction.
func (r *PostgresRepository) InsertTag(ctx context.Context, q db.DBTX, t domain.RFIDTag) (domain.RFIDTag, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.rfid_tags (
			id, workspace_id, epc, tid, tag_type, target_type,
			item_id, item_uom_id, batch_id, location_id,
			status, assigned_at, last_seen_at, created_at, updated_at, version
		)
		VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12, NULL, $12, $12, 1
		)
		RETURNING `+tagColumns,
		t.ID, t.WorkspaceID, t.EPC, t.TID, string(t.TagType), string(t.TargetType),
		t.ItemID, t.ItemUOMID, t.BatchID, t.LocationID,
		string(t.Status), t.CreatedAt,
	)
	saved, err := scanTag(row)
	if err != nil {
		return domain.RFIDTag{}, classifyRFIDPgError(err)
	}
	return saved, nil
}

// GetTagByEPC retrieves an RFID tag by normalized EPC inside workspaceID.
func (r *PostgresRepository) GetTagByEPC(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, normalizedEPC string) (domain.RFIDTag, error) {
	row := q.QueryRow(ctx, `
		SELECT `+tagColumns+`
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1 AND upper(btrim(epc)) = $2
	`, workspaceID, normalizedEPC)
	return scanTag(row)
}

// GetTagByID retrieves an RFID tag by ID inside workspaceID without locking.
func (r *PostgresRepository) GetTagByID(ctx context.Context, q db.DBTX, workspaceID, tagID uuid.UUID) (domain.RFIDTag, error) {
	row := q.QueryRow(ctx, `
		SELECT `+tagColumns+`
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, tagID)
	return scanTag(row)
}

// GetTagByIDForUpdate locks and retrieves an RFID tag by ID inside workspaceID.
func (r *PostgresRepository) GetTagByIDForUpdate(ctx context.Context, q db.DBTX, workspaceID, tagID uuid.UUID) (domain.RFIDTag, error) {
	row := q.QueryRow(ctx, `
		SELECT `+tagColumns+`
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, tagID)
	return scanTag(row)
}

// UpdateTag updates a locked rfid_tags row and increments version.
func (r *PostgresRepository) UpdateTag(ctx context.Context, q db.DBTX, t domain.RFIDTag, now time.Time) (domain.RFIDTag, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.rfid_tags
		SET epc = $3,
		    tid = $4,
		    tag_type = $5,
		    target_type = $6,
		    item_id = $7,
		    item_uom_id = $8,
		    batch_id = $9,
		    location_id = $10,
		    status = $11,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $12::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+tagColumns,
		t.WorkspaceID, t.ID, t.EPC, t.TID, string(t.TagType), string(t.TargetType),
		t.ItemID, t.ItemUOMID, t.BatchID, t.LocationID, string(t.Status), now,
	)
	updated, err := scanTag(row)
	if err != nil {
		return domain.RFIDTag{}, classifyRFIDPgError(err)
	}
	return updated, nil
}

// UpdateTagLastSeen updates last_seen_at on a tag seen during a scan session.
func (r *PostgresRepository) UpdateTagLastSeen(ctx context.Context, q db.DBTX, workspaceID, tagID uuid.UUID, seenAt time.Time) error {
	_, err := q.Exec(ctx, `
		UPDATE magatzem.rfid_tags
		SET last_seen_at = GREATEST(COALESCE(last_seen_at, $3::timestamptz), $3::timestamptz),
		    updated_at = GREATEST(updated_at, $3::timestamptz)
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, tagID, seenAt)
	return err
}

// ResolveTagsByEPCs resolves deduplicated EPCs in workspaceID along with item_kind, UOM factor_to_base, and batch details.
func (r *PostgresRepository) ResolveTagsByEPCs(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	normalizedEPCs []string,
) (map[string]ResolvedTagInfo, error) {
	out := make(map[string]ResolvedTagInfo, len(normalizedEPCs))
	if len(normalizedEPCs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		SELECT upper(btrim(rt.epc)) AS norm_epc,
		       rt.id, rt.workspace_id, rt.epc, rt.tid, rt.tag_type, rt.target_type,
		       rt.item_id, rt.item_uom_id, rt.batch_id, rt.location_id,
		       rt.status, rt.assigned_at, rt.last_seen_at, rt.created_at, rt.updated_at, rt.version,
		       i.item_kind, i.status,
		       iu.factor_to_base,
		       b.batch_code, b.expires_at::text
		FROM magatzem.rfid_tags rt
		LEFT JOIN magatzem.items i
		  ON i.workspace_id = rt.workspace_id AND i.id = rt.item_id
		LEFT JOIN magatzem.item_uoms iu
		  ON iu.workspace_id = rt.workspace_id AND iu.id = rt.item_uom_id
		LEFT JOIN magatzem.batches b
		  ON b.workspace_id = rt.workspace_id AND b.id = rt.batch_id
		WHERE rt.workspace_id = $1 AND upper(btrim(rt.epc)) = ANY($2::text[])
		ORDER BY rt.id ASC
		FOR UPDATE OF rt
	`, workspaceID, normalizedEPCs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var normEPC string
		var info ResolvedTagInfo
		var t domain.RFIDTag
		if err := rows.Scan(
			&normEPC,
			&t.ID, &t.WorkspaceID, &t.EPC, &t.TID, &t.TagType, &t.TargetType,
			&t.ItemID, &t.ItemUOMID, &t.BatchID, &t.LocationID,
			&t.Status, &t.AssignedAt, &t.LastSeenAt, &t.CreatedAt, &t.UpdatedAt, &t.Version,
			&info.ItemKind, &info.ItemStatus,
			&info.FactorToBase,
			&info.BatchCode, &info.ExpiresAt,
		); err != nil {
			return nil, err
		}
		info.Tag = t
		out[normEPC] = info
	}
	return out, rows.Err()
}

// GetStockBalanceQty materializes (if absent) and locks the stock_balances row for (itemID, locationID) within workspaceID.
func (r *PostgresRepository) GetStockBalanceQty(ctx context.Context, q db.DBTX, workspaceID, itemID, locationID uuid.UUID, now time.Time) (int, error) {
	if _, err := q.Exec(ctx, `
		INSERT INTO magatzem.stock_balances (workspace_id, item_id, location_id, qty_on_hand, updated_at)
		VALUES ($1, $2, $3, 0, $4)
		ON CONFLICT (workspace_id, item_id, location_id) DO NOTHING
	`, workspaceID, itemID, locationID, now); err != nil {
		return 0, err
	}
	var qty int
	err := q.QueryRow(ctx, `
		SELECT qty_on_hand
		FROM magatzem.stock_balances
		WHERE workspace_id = $1 AND item_id = $2 AND location_id = $3
		FOR UPDATE
	`, workspaceID, itemID, locationID).Scan(&qty)
	return qty, err
}

// LookupTagItemIDsByEPCs returns distinct non-null item_id references for normalizedEPCs without locking rows,
// allowing callers to lock items (FOR SHARE) in ascending UUID order before locking locations and rfid_tags.
func (r *PostgresRepository) LookupTagItemIDsByEPCs(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	normalizedEPCs []string,
) ([]uuid.UUID, error) {
	if len(normalizedEPCs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT DISTINCT rt.item_id
		FROM magatzem.rfid_tags rt
		WHERE rt.workspace_id = $1
		  AND upper(btrim(rt.epc)) = ANY($2::text[])
		  AND rt.item_id IS NOT NULL
		ORDER BY rt.item_id ASC
	`, workspaceID, normalizedEPCs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// LockItemsForShare acquires FOR SHARE locks on itemIDs in ascending UUID order within workspaceID.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
func (r *PostgresRepository) LockItemsForShare(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	itemIDs []uuid.UUID,
) error {
	seen := make(map[uuid.UUID]struct{}, len(itemIDs))
	sorted := make([]uuid.UUID, 0, len(itemIDs))
	for _, id := range itemIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	if len(sorted) == 0 {
		return nil
	}
	slices.SortFunc(sorted, func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})

	rows, err := q.Query(ctx, `
		SELECT id
		FROM magatzem.items
		WHERE workspace_id = $1 AND id = ANY($2::uuid[])
		ORDER BY id ASC
		FOR SHARE
	`, workspaceID, sorted)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

// LockItemUOMsForShare acquires FOR SHARE locks on uomIDs in ascending UUID order within workspaceID.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
func (r *PostgresRepository) LockItemUOMsForShare(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	uomIDs []uuid.UUID,
) error {
	seen := make(map[uuid.UUID]struct{}, len(uomIDs))
	sorted := make([]uuid.UUID, 0, len(uomIDs))
	for _, id := range uomIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	if len(sorted) == 0 {
		return nil
	}
	slices.SortFunc(sorted, func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})

	rows, err := q.Query(ctx, `
		SELECT id
		FROM magatzem.item_uoms
		WHERE workspace_id = $1 AND id = ANY($2::uuid[])
		ORDER BY id ASC
		FOR SHARE
	`, workspaceID, sorted)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

// VerifyActiveLocations checks that all requested locationIDs exist and are active in workspaceID.
func (r *PostgresRepository) VerifyActiveLocations(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, locationIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	seen := make(map[uuid.UUID]struct{}, len(locationIDs))
	sorted := make([]uuid.UUID, 0, len(locationIDs))
	for _, id := range locationIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	out := make(map[uuid.UUID]string, len(sorted))
	if len(sorted) == 0 {
		return out, nil
	}
	slices.SortFunc(sorted, func(a, b uuid.UUID) int {
		return bytes.Compare(a[:], b[:])
	})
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
	for rows.Next() {
		var id uuid.UUID
		var status string
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	return out, rows.Err()
}

// LockOperationIdempotency acquires a transaction-scoped advisory lock on (workspaceID, operationID).
func (r *PostgresRepository) LockOperationIdempotency(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID) error {
	_, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mag_op_idem'), hashtext($1::text || ':' || $2::text))`, workspaceID.String(), operationID.String())
	return err
}

// GetOperationReceipt returns an existing receipt from magatzem.sync_operation_receipts.
func (r *PostgresRepository) GetOperationReceipt(ctx context.Context, q db.DBTX, workspaceID, operationID uuid.UUID) (StoredOperationReceipt, error) {
	var rec StoredOperationReceipt
	err := q.QueryRow(ctx, `
		SELECT action, status, error_code, response_json
		FROM magatzem.sync_operation_receipts
		WHERE workspace_id = $1 AND operation_id = $2
	`, workspaceID, operationID).Scan(&rec.Action, &rec.Status, &rec.ErrorCode, &rec.ResponseJSON)
	return rec, err
}

// InsertOperationReceipt persists an idempotent receipt inside the caller's transaction.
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

// InsertScanSession creates an initial external_scan_sessions record inside the caller's transaction.
func (r *PostgresRepository) InsertScanSession(ctx context.Context, q db.DBTX, s ScanSessionRow) error {
	_, err := q.Exec(ctx, `
		INSERT INTO magatzem.external_scan_sessions (
			id, workspace_id, source_app, reader_id, antenna_id, capture_method,
			direction, location_id, target_location_id, raw_tag_count, deduplicated_count,
			unknown_tag_count, status, integration_token_id, operation_id, captured_at, processed_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
	`,
		s.ID, s.WorkspaceID, s.SourceApp, s.ReaderID, s.AntennaID, s.CaptureMethod,
		string(s.Direction), s.LocationID, s.TargetLocationID, s.RawTagCount, s.DeduplicatedCount,
		s.UnknownTagCount, string(s.Status), s.IntegrationTokenID, s.OperationID, s.CapturedAt, s.ProcessedAt,
	)
	if err != nil {
		return classifyRFIDPgError(err)
	}
	return nil
}

// UpdateScanSessionOutcome finalizes unknown_tag_count, status, and processed_at on external_scan_sessions.
func (r *PostgresRepository) UpdateScanSessionOutcome(
	ctx context.Context,
	q db.DBTX,
	workspaceID, sessionID uuid.UUID,
	unknownTagCount int,
	status domain.ScanSessionStatus,
	processedAt time.Time,
) error {
	_, err := q.Exec(ctx, `
		UPDATE magatzem.external_scan_sessions
		SET unknown_tag_count = $3,
		    status = $4,
		    processed_at = $5
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, sessionID, unknownTagCount, string(status), processedAt)
	return err
}

// InsertScanEvent records a deduplicated read event on magatzem.external_scan_events.
func (r *PostgresRepository) InsertScanEvent(ctx context.Context, q db.DBTX, ev ScanEventRow) error {
	_, err := q.Exec(ctx, `
		INSERT INTO magatzem.external_scan_events (
			id, workspace_id, session_id, epc, tid, rfid_tag_id, rssi,
			first_seen_at, last_seen_at, read_count, resolution, error_code
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`,
		ev.ID, ev.WorkspaceID, ev.SessionID, ev.EPC, ev.TID, ev.RFIDTagID, ev.RSSI,
		ev.FirstSeenAt, ev.LastSeenAt, ev.ReadCount, string(ev.Resolution), ev.ErrorCode,
	)
	return err
}

// AppendSyncChange records a sync_change_log entry inside the caller's transaction using
// the shared mag_sync_log workspace advisory lock so bigserial seq matches commit order.
func (r *PostgresRepository) AppendSyncChange(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	audience, entityType string,
	entityID uuid.UUID,
	changeKind string,
	payload any,
	occurredAt time.Time,
) (int64, error) {
	if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mag_sync_log'), hashtext($1::text))`, workspaceID.String()); err != nil {
		return 0, fmt.Errorf("lock workspace sync log: %w", err)
	}
	rawPayload := []byte("{}")
	if payload != nil {
		var err error
		rawPayload, err = json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("marshal sync payload: %w", err)
		}
	}
	var seq int64
	err := q.QueryRow(ctx, `
		INSERT INTO magatzem.sync_change_log
			(workspace_id, audience, entity_type, entity_id, change_kind, payload_json, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
		RETURNING seq
	`, workspaceID, audience, entityType, entityID, changeKind, string(rawPayload), occurredAt).Scan(&seq)
	return seq, err
}

func classifyRFIDPgError(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case "23505":
		switch pgErr.ConstraintName {
		case "uq_mag_rfid_epc", "uq_mag_rfid_tid":
			return domain.ErrDuplicateEPC
		case "rfid_tags_pkey", "uq_mag_rfid_ws_id":
			return &domain.RuleError{Field: "id", Message: "An RFID tag with this id already exists.", Unprocessable: true}
		case "uq_mag_ess_ws_op":
			return &domain.RuleError{Field: "operationId", Message: "A scan session with this operationId already exists.", Unprocessable: true}
		}
	case "23503":
		switch pgErr.ConstraintName {
		case "fk_mag_rfid_item":
			return &domain.RuleError{Field: "itemId", Message: "itemId does not exist in workspace.", Unprocessable: true}
		case "fk_mag_rfid_uom":
			return &domain.RuleError{Field: "itemUomId", Message: "itemUomId does not belong to itemId in workspace.", Unprocessable: true}
		case "fk_mag_rfid_batch":
			return &domain.RuleError{Field: "batchId", Message: "batchId does not belong to itemId in workspace.", Unprocessable: true}
		case "fk_mag_rfid_loc", "fk_mag_ess_loc":
			return &domain.RuleError{Field: "locationId", Message: "locationId does not exist in workspace.", Unprocessable: true}
		case "fk_mag_ess_tloc":
			return &domain.RuleError{Field: "targetLocationId", Message: "targetLocationId does not exist in workspace.", Unprocessable: true}
		}
	}
	return err
}
