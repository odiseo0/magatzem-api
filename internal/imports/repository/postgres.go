package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// ImportJob mirrors a row in magatzem.import_jobs.
type ImportJob struct {
	ID                 uuid.UUID           `json:"id"`
	WorkspaceID        uuid.UUID           `json:"workspaceId"`
	EntityKind         domain.EntityKind   `json:"entityKind"`
	SourceMediaID      uuid.UUID           `json:"sourceMediaId"`
	ErrorReportMediaID *uuid.UUID          `json:"errorReportMediaId,omitempty"`
	FileFormat         domain.FileFormat   `json:"fileFormat"`
	SheetName          *string             `json:"sheetName,omitempty"`
	HeaderRow          int                 `json:"headerRow"`
	EncodingUsed       string              `json:"encodingUsed"`
	DelimiterUsed      *string             `json:"delimiterUsed,omitempty"`
	ImportMode         domain.ImportMode   `json:"importMode"`
	CommitPolicy       domain.CommitPolicy `json:"commitPolicy"`
	DateFormat         domain.DateFormat   `json:"dateFormat"`
	DecimalFormat      domain.DecimalFormat `json:"decimalFormat"`
	MappingJSON        json.RawMessage     `json:"mapping"`
	PreviewJSON        json.RawMessage     `json:"preview"`
	WarningsJSON       json.RawMessage     `json:"warnings"`
	Status             domain.JobStatus    `json:"status"`
	TotalRows          int                 `json:"totalRows"`
	ValidRows          int                 `json:"validRows"`
	ErrorRows          int                 `json:"errorRows"`
	CommittedRows      int                 `json:"committedRows"`
	SkippedRows        int                 `json:"skippedRows"`
	ErrorSummary       *string             `json:"errorSummary,omitempty"`
	CreatedByUserID    uuid.UUID           `json:"createdByUserId"`
	StartedAt          *time.Time          `json:"startedAt,omitempty"`
	FinishedAt         *time.Time          `json:"finishedAt,omitempty"`
	CreatedAt          time.Time           `json:"createdAt"`
	UpdatedAt          time.Time           `json:"updatedAt"`
}

// ImportJobRow mirrors a staged row in magatzem.import_job_rows.
type ImportJobRow struct {
	ID                uuid.UUID        `json:"id"`
	WorkspaceID       uuid.UUID        `json:"workspaceId"`
	ImportJobID       uuid.UUID        `json:"importJobId"`
	RowNumber         int              `json:"rowNumber"`
	RowOperationID    uuid.UUID        `json:"rowOperationId"`
	RowStatus         domain.RowStatus `json:"rowStatus"`
	NaturalKey        *string          `json:"naturalKey,omitempty"`
	RawJSON           json.RawMessage  `json:"raw"`
	NormalizedJSON    json.RawMessage  `json:"normalized,omitempty"`
	ErrorsJSON        json.RawMessage  `json:"errors"`
	CommittedEntityID *uuid.UUID       `json:"committedEntityId,omitempty"`
	CreatedAt         time.Time        `json:"createdAt"`
	UpdatedAt         time.Time        `json:"updatedAt"`
}

// RowCommitUpdate carries per-row outcome written inside the commit transaction.
type RowCommitUpdate struct {
	RowID             uuid.UUID
	RowStatus         domain.RowStatus
	CommittedEntityID *uuid.UUID
	ErrorsJSON        json.RawMessage
}

// JobValidationUpdate carries fields updated after running Dry-Run Validate.
type JobValidationUpdate struct {
	SheetName          *string
	HeaderRow          int
	EncodingUsed       string
	DelimiterUsed      *string
	ImportMode         domain.ImportMode
	CommitPolicy       domain.CommitPolicy
	DateFormat         domain.DateFormat
	DecimalFormat      domain.DecimalFormat
	MappingJSON        json.RawMessage
	WarningsJSON       json.RawMessage
	ErrorReportMediaID *uuid.UUID
	Status             domain.JobStatus
	TotalRows          int
	ValidRows          int
	ErrorRows          int
	CommittedRows      int
	SkippedRows        int
	ErrorSummary       *string
	UpdatedAt          time.Time
}

// MappingTemplate mirrors a row in magatzem.import_mapping_templates.
type MappingTemplate struct {
	ID              uuid.UUID         `json:"id"`
	WorkspaceID     uuid.UUID         `json:"workspaceId"`
	EntityKind      domain.EntityKind `json:"entityKind"`
	Name            string            `json:"name"`
	MappingJSON     json.RawMessage   `json:"mapping"`
	OptionsJSON     json.RawMessage   `json:"options"`
	CreatedByUserID uuid.UUID         `json:"createdByUserId"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// LocationLookup represents an existing location fetched via batch query.
type LocationLookup struct {
	ID          uuid.UUID
	ParentID    *uuid.UUID
	Code        string
	QRToken     string
	RFIDEPC     *string
	Depth       int
	AncestorIDs []uuid.UUID
	Version     int
	Status      string
}

// SupplierLookup represents an existing supplier fetched via batch query.
type SupplierLookup struct {
	ID      uuid.UUID
	Name    string
	Version int
	Status  string
}

// ItemLookup represents an existing item fetched via batch query.
type ItemLookup struct {
	ID                uuid.UUID
	SKU               *string
	Barcode           *string
	QRToken           string
	TemplateItemCode  *string
	ItemKind          string
	BaseUnit          string
	DefaultLocationID *uuid.UUID
	MinStock          *int
	ParLevel          *int
	Currency          *string
	AssetStatus       *string
	Version           int
	Status            string
}

// ItemUOMLookup represents an existing item UOM fetched via batch query.
type ItemUOMLookup struct {
	ID           uuid.UUID
	ItemID       uuid.UUID
	UOMCode      string
	Barcode      *string
	FactorToBase int
	UsageRole    string
	Version      int
}

// RFIDTagLookup represents an existing RFID tag fetched via batch query.
type RFIDTagLookup struct {
	ID         uuid.UUID
	EPC        string
	TID        *string
	TargetType string
	Version    int
	Status     string
}

// BatchLookup represents an existing batch fetched via batch query for initial_stock validation.
type BatchLookup struct {
	ID               uuid.UUID
	ItemID           uuid.UUID
	LocationID       uuid.UUID
	BatchCode        string
	ExpiresAt        time.Time
	QtyRemaining     int
	Status           string
	QuarantineReason *string
}

// PostgresRepository implements staging persistence, mapping templates, and batch lookups
// using db.DBTX without managing transaction boundaries.
type PostgresRepository struct{}

// NewPostgresRepository constructs an imports PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

type rowScanner interface {
	Scan(dest ...any) error
}

const importJobColumns = `id, workspace_id, entity_kind, source_media_id, error_report_media_id,
	file_format, sheet_name, header_row, encoding_used, delimiter_used,
	import_mode, commit_policy, date_format, decimal_format,
	mapping_json, preview_json, warnings_json, status,
	total_rows, valid_rows, error_rows, committed_rows, skipped_rows,
	error_summary, created_by_user_id, started_at, finished_at, created_at, updated_at`

func scanImportJob(s rowScanner) (ImportJob, error) {
	var j ImportJob
	err := s.Scan(
		&j.ID,
		&j.WorkspaceID,
		&j.EntityKind,
		&j.SourceMediaID,
		&j.ErrorReportMediaID,
		&j.FileFormat,
		&j.SheetName,
		&j.HeaderRow,
		&j.EncodingUsed,
		&j.DelimiterUsed,
		&j.ImportMode,
		&j.CommitPolicy,
		&j.DateFormat,
		&j.DecimalFormat,
		&j.MappingJSON,
		&j.PreviewJSON,
		&j.WarningsJSON,
		&j.Status,
		&j.TotalRows,
		&j.ValidRows,
		&j.ErrorRows,
		&j.CommittedRows,
		&j.SkippedRows,
		&j.ErrorSummary,
		&j.CreatedByUserID,
		&j.StartedAt,
		&j.FinishedAt,
		&j.CreatedAt,
		&j.UpdatedAt,
	)
	return j, err
}

const importJobRowColumns = `id, workspace_id, import_job_id, row_number, row_operation_id, row_status,
	natural_key, raw_json, normalized_json, errors_json, committed_entity_id, created_at, updated_at`

func scanImportJobRow(s rowScanner) (ImportJobRow, error) {
	var r ImportJobRow
	err := s.Scan(
		&r.ID,
		&r.WorkspaceID,
		&r.ImportJobID,
		&r.RowNumber,
		&r.RowOperationID,
		&r.RowStatus,
		&r.NaturalKey,
		&r.RawJSON,
		&r.NormalizedJSON,
		&r.ErrorsJSON,
		&r.CommittedEntityID,
		&r.CreatedAt,
		&r.UpdatedAt,
	)
	return r, err
}

func jsonOrDefault(raw json.RawMessage, fallback string) []byte {
	if len(raw) == 0 {
		return []byte(fallback)
	}
	return []byte(raw)
}

// InsertJob creates a new import_jobs record inside the caller's transaction.
func (r *PostgresRepository) InsertJob(ctx context.Context, q db.DBTX, job ImportJob) (ImportJob, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.import_jobs (
			id, workspace_id, entity_kind, source_media_id, error_report_media_id,
			file_format, sheet_name, header_row, encoding_used, delimiter_used,
			import_mode, commit_policy, date_format, decimal_format,
			mapping_json, preview_json, warnings_json, status,
			total_rows, valid_rows, error_rows, committed_rows, skipped_rows,
			error_summary, created_by_user_id, created_at, updated_at
		)
		VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, $10,
			$11, $12, $13, $14,
			$15::jsonb, $16::jsonb, $17::jsonb, $18,
			$19, $20, $21, $22, $23,
			$24, $25, $26, $26
		)
		RETURNING `+importJobColumns,
		job.ID,
		job.WorkspaceID,
		string(job.EntityKind),
		job.SourceMediaID,
		job.ErrorReportMediaID,
		string(job.FileFormat),
		job.SheetName,
		job.HeaderRow,
		job.EncodingUsed,
		job.DelimiterUsed,
		string(job.ImportMode),
		string(job.CommitPolicy),
		string(job.DateFormat),
		string(job.DecimalFormat),
		jsonOrDefault(job.MappingJSON, "{}"),
		jsonOrDefault(job.PreviewJSON, "{}"),
		jsonOrDefault(job.WarningsJSON, "[]"),
		string(job.Status),
		job.TotalRows,
		job.ValidRows,
		job.ErrorRows,
		job.CommittedRows,
		job.SkippedRows,
		job.ErrorSummary,
		job.CreatedByUserID,
		job.CreatedAt,
	)
	return scanImportJob(row)
}

// GetJobByID loads an import job strictly scoped to workspaceID.
func (r *PostgresRepository) GetJobByID(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID) (ImportJob, error) {
	row := q.QueryRow(ctx, `
		SELECT `+importJobColumns+`
		FROM magatzem.import_jobs
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, jobID)
	j, err := scanImportJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportJob{}, domain.ErrNotFound
	}
	return j, err
}

// GetJobForUpdate locks and loads an import job strictly scoped to workspaceID.
func (r *PostgresRepository) GetJobForUpdate(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID) (ImportJob, error) {
	row := q.QueryRow(ctx, `
		SELECT `+importJobColumns+`
		FROM magatzem.import_jobs
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, jobID)
	j, err := scanImportJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportJob{}, domain.ErrNotFound
	}
	return j, err
}

// UpdateJobValidation persists dry-run counts, warnings, options, and status for an import job.
func (r *PostgresRepository) UpdateJobValidation(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID, u JobValidationUpdate) (ImportJob, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.import_jobs
		SET sheet_name = $3,
		    header_row = $4,
		    encoding_used = $5,
		    delimiter_used = $6,
		    import_mode = $7,
		    commit_policy = $8,
		    date_format = $9,
		    decimal_format = $10,
		    mapping_json = $11::jsonb,
		    warnings_json = $12::jsonb,
		    error_report_media_id = $13,
		    status = $14,
		    total_rows = $15,
		    valid_rows = $16,
		    error_rows = $17,
		    committed_rows = $18,
		    skipped_rows = $19,
		    error_summary = $20,
		    updated_at = GREATEST(updated_at, $21::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+importJobColumns,
		workspaceID,
		jobID,
		u.SheetName,
		u.HeaderRow,
		u.EncodingUsed,
		u.DelimiterUsed,
		string(u.ImportMode),
		string(u.CommitPolicy),
		string(u.DateFormat),
		string(u.DecimalFormat),
		jsonOrDefault(u.MappingJSON, "{}"),
		jsonOrDefault(u.WarningsJSON, "[]"),
		u.ErrorReportMediaID,
		string(u.Status),
		u.TotalRows,
		u.ValidRows,
		u.ErrorRows,
		u.CommittedRows,
		u.SkippedRows,
		u.ErrorSummary,
		u.UpdatedAt,
	)
	j, err := scanImportJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportJob{}, domain.ErrNotFound
	}
	return j, err
}

// MarkJobCommitting sets an import job into committing state (with optional immediate startedAt or nil for worker queue).
func (r *PostgresRepository) MarkJobCommitting(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID, startedAt *time.Time, now time.Time) (ImportJob, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.import_jobs
		SET status = 'committing',
		    started_at = $3,
		    finished_at = NULL,
		    error_summary = NULL,
		    updated_at = GREATEST(updated_at, $4::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+importJobColumns,
		workspaceID, jobID, startedAt, now,
	)
	j, err := scanImportJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportJob{}, domain.ErrNotFound
	}
	return j, err
}

// ClaimNextCommittingJob atomically claims one queued committing job using FOR UPDATE SKIP LOCKED.
func (r *PostgresRepository) ClaimNextCommittingJob(ctx context.Context, q db.DBTX, now time.Time) (ImportJob, bool, error) {
	row := q.QueryRow(ctx, `
		WITH next_job AS (
			SELECT id
			FROM magatzem.import_jobs
			WHERE status = 'committing' AND started_at IS NULL
			ORDER BY created_at ASC, id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE magatzem.import_jobs j
		SET started_at = $1,
		    updated_at = GREATEST(j.updated_at, $1::timestamptz)
		FROM next_job
		WHERE j.id = next_job.id
		RETURNING j.id, j.workspace_id, j.entity_kind, j.source_media_id, j.error_report_media_id,
			j.file_format, j.sheet_name, j.header_row, j.encoding_used, j.delimiter_used,
			j.import_mode, j.commit_policy, j.date_format, j.decimal_format,
			j.mapping_json, j.preview_json, j.warnings_json, j.status,
			j.total_rows, j.valid_rows, j.error_rows, j.committed_rows, j.skipped_rows,
			j.error_summary, j.created_by_user_id, j.started_at, j.finished_at, j.created_at, j.updated_at
	`, now)
	j, err := scanImportJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportJob{}, false, nil
	}
	if err != nil {
		return ImportJob{}, false, err
	}
	return j, true, nil
}

// RecoverStuckCommittingJobs resets in-progress committing jobs interrupted by process shutdown so workers resume idempotently.
func (r *PostgresRepository) RecoverStuckCommittingJobs(ctx context.Context, q db.DBTX, now time.Time) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE magatzem.import_jobs
		SET started_at = NULL,
		    updated_at = GREATEST(updated_at, $1::timestamptz)
		WHERE status = 'committing' AND started_at IS NOT NULL
	`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// CompleteJob finalizes a committing import job as completed or completed_with_errors.
func (r *PostgresRepository) CompleteJob(
	ctx context.Context,
	q db.DBTX,
	workspaceID, jobID uuid.UUID,
	status domain.JobStatus,
	committedRows, skippedRows, errorRows int,
	errorReportMediaID *uuid.UUID,
	errorSummary *string,
	finishedAt time.Time,
) (ImportJob, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.import_jobs
		SET status = $3,
		    committed_rows = $4,
		    skipped_rows = $5,
		    error_rows = $6,
		    error_report_media_id = COALESCE($7, error_report_media_id),
		    error_summary = $8,
		    finished_at = $9,
		    updated_at = GREATEST(updated_at, $9::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+importJobColumns,
		workspaceID, jobID, string(status),
		committedRows, skippedRows, errorRows,
		errorReportMediaID, errorSummary, finishedAt,
	)
	j, err := scanImportJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportJob{}, domain.ErrNotFound
	}
	return j, err
}

// FailJob transitions an import job to failed with an error summary.
func (r *PostgresRepository) FailJob(
	ctx context.Context,
	q db.DBTX,
	workspaceID, jobID uuid.UUID,
	committedRows, skippedRows, errorRows int,
	errorReportMediaID *uuid.UUID,
	errorSummary string,
	finishedAt time.Time,
) (ImportJob, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.import_jobs
		SET status = 'failed',
		    committed_rows = $3,
		    skipped_rows = $4,
		    error_rows = $5,
		    error_report_media_id = COALESCE($6, error_report_media_id),
		    error_summary = $7,
		    finished_at = $8,
		    updated_at = GREATEST(updated_at, $8::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+importJobColumns,
		workspaceID, jobID, committedRows, skippedRows, errorRows, errorReportMediaID, errorSummary, finishedAt,
	)
	j, err := scanImportJob(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportJob{}, domain.ErrNotFound
	}
	return j, err
}

// ReplaceJobRows clears prior staged rows and inserts rows via batched SendBatch (zero CopyFrom).
func (r *PostgresRepository) ReplaceJobRows(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID, rows []ImportJobRow) error {
	if _, err := q.Exec(ctx, `
		DELETE FROM magatzem.import_job_rows
		WHERE workspace_id = $1 AND import_job_id = $2
	`, workspaceID, jobID); err != nil {
		return fmt.Errorf("clear existing staged rows: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}

	const batchChunk = 500
	const insertSQL = `
		INSERT INTO magatzem.import_job_rows (
			id, workspace_id, import_job_id, row_number, row_operation_id, row_status,
			natural_key, raw_json, normalized_json, errors_json, committed_entity_id,
			created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::jsonb, $11, $12, $12)
	`
	for start := 0; start < len(rows); start += batchChunk {
		end := min(start+batchChunk, len(rows))
		chunk := rows[start:end]
		batch := &pgx.Batch{}
		for _, row := range chunk {
			var normArg any
			if len(row.NormalizedJSON) > 0 {
				normArg = string(row.NormalizedJSON)
			}
			batch.Queue(
				insertSQL,
				row.ID,
				workspaceID,
				jobID,
				row.RowNumber,
				row.RowOperationID,
				string(row.RowStatus),
				row.NaturalKey,
				string(jsonOrDefault(row.RawJSON, "{}")),
				normArg,
				string(jsonOrDefault(row.ErrorsJSON, "[]")),
				row.CommittedEntityID,
				row.CreatedAt,
			)
		}
		br := q.SendBatch(ctx, batch)
		for range chunk {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return fmt.Errorf("insert staged rows batch: %w", err)
			}
		}
		if err := br.Close(); err != nil {
			return fmt.Errorf("close staged rows batch: %w", err)
		}
	}
	return nil
}

// ListJobRows loads staged rows for a job ordered deterministically by row_number.
func (r *PostgresRepository) ListJobRows(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID) ([]ImportJobRow, error) {
	rows, err := q.Query(ctx, `
		SELECT `+importJobRowColumns+`
		FROM magatzem.import_job_rows
		WHERE workspace_id = $1 AND import_job_id = $2
		ORDER BY row_number ASC
	`, workspaceID, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ImportJobRow
	for rows.Next() {
		item, err := scanImportJobRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListJobRowsByStatus loads staged rows matching any of statuses ordered by row_number.
func (r *PostgresRepository) ListJobRowsByStatus(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID, statuses []domain.RowStatus) ([]ImportJobRow, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	strStatuses := make([]string, len(statuses))
	for i, s := range statuses {
		strStatuses[i] = string(s)
	}
	rows, err := q.Query(ctx, `
		SELECT `+importJobRowColumns+`
		FROM magatzem.import_job_rows
		WHERE workspace_id = $1 AND import_job_id = $2 AND row_status = ANY($3)
		ORDER BY row_number ASC
	`, workspaceID, jobID, strStatuses)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ImportJobRow
	for rows.Next() {
		item, err := scanImportJobRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// MarkRowsCommitOutcome updates row_status, committed_entity_id, and errors_json for a commit chunk via SendBatch.
func (r *PostgresRepository) MarkRowsCommitOutcome(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID, updates []RowCommitUpdate, now time.Time) error {
	if len(updates) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	const updateSQL = `
		UPDATE magatzem.import_job_rows
		SET row_status = $4,
		    committed_entity_id = $5,
		    errors_json = $6::jsonb,
		    updated_at = GREATEST(updated_at, $7::timestamptz)
		WHERE workspace_id = $1 AND import_job_id = $2 AND id = $3
	`
	for _, u := range updates {
		batch.Queue(
			updateSQL,
			workspaceID,
			jobID,
			u.RowID,
			string(u.RowStatus),
			u.CommittedEntityID,
			string(jsonOrDefault(u.ErrorsJSON, "[]")),
			now,
		)
	}
	br := q.SendBatch(ctx, batch)
	for range updates {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("update committed row state: %w", err)
		}
	}
	return br.Close()
}

// RowStatusCounts aggregates staged row counts per status for a job.
type RowStatusCounts struct {
	Total     int
	Pending   int
	Valid     int
	Error     int
	Committed int
	Skipped   int
}

// CountRowStatuses aggregates row counts by row_status in a single query.
func (r *PostgresRepository) CountRowStatuses(ctx context.Context, q db.DBTX, workspaceID, jobID uuid.UUID) (RowStatusCounts, error) {
	var c RowStatusCounts
	err := q.QueryRow(ctx, `
		SELECT
			COUNT(*)::integer,
			COUNT(*) FILTER (WHERE row_status = 'pending')::integer,
			COUNT(*) FILTER (WHERE row_status = 'valid')::integer,
			COUNT(*) FILTER (WHERE row_status = 'error')::integer,
			COUNT(*) FILTER (WHERE row_status = 'committed')::integer,
			COUNT(*) FILTER (WHERE row_status = 'skipped')::integer
		FROM magatzem.import_job_rows
		WHERE workspace_id = $1 AND import_job_id = $2
	`, workspaceID, jobID).Scan(&c.Total, &c.Pending, &c.Valid, &c.Error, &c.Committed, &c.Skipped)
	return c, err
}

// ListMappingTemplates lists saved mapping templates in a workspace, optionally filtered by entityKind.
func (r *PostgresRepository) ListMappingTemplates(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, entityKind *domain.EntityKind) ([]MappingTemplate, error) {
	var ek string
	if entityKind != nil {
		ek = string(*entityKind)
	}
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, entity_kind, name, mapping_json, options_json, created_by_user_id, created_at, updated_at
		FROM magatzem.import_mapping_templates
		WHERE workspace_id = $1 AND ($2 = '' OR entity_kind = $2)
		ORDER BY entity_kind ASC, lower(btrim(name)) ASC, id ASC
	`, workspaceID, ek)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MappingTemplate
	for rows.Next() {
		var tpl MappingTemplate
		if err := rows.Scan(
			&tpl.ID, &tpl.WorkspaceID, &tpl.EntityKind, &tpl.Name,
			&tpl.MappingJSON, &tpl.OptionsJSON, &tpl.CreatedByUserID,
			&tpl.CreatedAt, &tpl.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, tpl)
	}
	return out, rows.Err()
}

// InsertMappingTemplate inserts a reusable mapping template inside the caller's transaction.
func (r *PostgresRepository) InsertMappingTemplate(ctx context.Context, q db.DBTX, tpl MappingTemplate) (MappingTemplate, error) {
	var out MappingTemplate
	err := q.QueryRow(ctx, `
		INSERT INTO magatzem.import_mapping_templates (
			id, workspace_id, entity_kind, name, mapping_json, options_json,
			created_by_user_id, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6::jsonb, $7, $8, $8)
		RETURNING id, workspace_id, entity_kind, name, mapping_json, options_json, created_by_user_id, created_at, updated_at
	`,
		tpl.ID,
		tpl.WorkspaceID,
		string(tpl.EntityKind),
		tpl.Name,
		string(jsonOrDefault(tpl.MappingJSON, "{}")),
		string(jsonOrDefault(tpl.OptionsJSON, "{}")),
		tpl.CreatedByUserID,
		tpl.CreatedAt,
	).Scan(
		&out.ID, &out.WorkspaceID, &out.EntityKind, &out.Name,
		&out.MappingJSON, &out.OptionsJSON, &out.CreatedByUserID,
		&out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return MappingTemplate{}, domain.ErrConflict
		}
		return MappingTemplate{}, err
	}
	return out, nil
}

// DeleteMappingTemplate removes a mapping template scoped to workspaceID.
func (r *PostgresRepository) DeleteMappingTemplate(ctx context.Context, q db.DBTX, workspaceID, templateID uuid.UUID) error {
	tag, err := q.Exec(ctx, `
		DELETE FROM magatzem.import_mapping_templates
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, templateID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// GetWorkspaceTimezone returns the configured IANA timezone for workspaceID.
func (r *PostgresRepository) GetWorkspaceTimezone(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) (string, error) {
	var tz string
	err := q.QueryRow(ctx, `
		SELECT time_zone
		FROM magatzem.workspaces
		WHERE id = $1
	`, workspaceID).Scan(&tz)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return tz, err
}

// LookupLocationsByKeys batch-fetches locations matching normalized codes, qr_tokens, or rfid_epcs,
// including tree depth (root = 1, bounded <= 64) and ancestor path IDs for hierarchy validation.
func (r *PostgresRepository) LookupLocationsByKeys(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, lowerCodes, qrTokens, upperRFIDEPCs []string) ([]LocationLookup, error) {
	if len(lowerCodes) == 0 && len(qrTokens) == 0 && len(upperRFIDEPCs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		WITH RECURSIVE loc_tree AS (
			SELECT id, workspace_id, parent_id, code, qr_token, rfid_epc, version, status,
			       1 AS depth, ARRAY[id] AS visited
			FROM magatzem.locations
			WHERE workspace_id = $1 AND parent_id IS NULL
			UNION ALL
			SELECT c.id, c.workspace_id, c.parent_id, c.code, c.qr_token, c.rfid_epc, c.version, c.status,
			       p.depth + 1, p.visited || c.id
			FROM magatzem.locations c
			JOIN loc_tree p ON p.workspace_id = c.workspace_id AND c.parent_id = p.id
			WHERE p.depth < 64 AND NOT (c.id = ANY(p.visited))
		)
		SELECT id, parent_id, code, qr_token, rfid_epc, depth, visited, version, status
		FROM loc_tree
		WHERE lower(btrim(code)) = ANY($2)
		   OR qr_token = ANY($3)
		   OR (rfid_epc IS NOT NULL AND upper(btrim(rfid_epc)) = ANY($4))
	`, workspaceID, nonNilStrings(lowerCodes), nonNilStrings(qrTokens), nonNilStrings(upperRFIDEPCs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LocationLookup
	for rows.Next() {
		var l LocationLookup
		if err := rows.Scan(&l.ID, &l.ParentID, &l.Code, &l.QRToken, &l.RFIDEPC, &l.Depth, &l.AncestorIDs, &l.Version, &l.Status); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// LookupLocationsByIDs batch-fetches locations by ID (used e.g. to check item default_location_id active status).
func (r *PostgresRepository) LookupLocationsByIDs(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, ids []uuid.UUID) ([]LocationLookup, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, parent_id, code, qr_token, rfid_epc, 1 AS depth, ARRAY[id] AS visited, version, status
		FROM magatzem.locations
		WHERE workspace_id = $1 AND id = ANY($2)
	`, workspaceID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LocationLookup
	for rows.Next() {
		var l LocationLookup
		if err := rows.Scan(&l.ID, &l.ParentID, &l.Code, &l.QRToken, &l.RFIDEPC, &l.Depth, &l.AncestorIDs, &l.Version, &l.Status); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// LookupSuppliersByLowerNames batch-fetches suppliers matching lower(btrim(name)) = ANY($2).
func (r *PostgresRepository) LookupSuppliersByLowerNames(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, lowerNames []string) ([]SupplierLookup, error) {
	if len(lowerNames) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, name, version, status
		FROM magatzem.suppliers
		WHERE workspace_id = $1 AND lower(btrim(name)) = ANY($2)
	`, workspaceID, lowerNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SupplierLookup
	for rows.Next() {
		var s SupplierLookup
		if err := rows.Scan(&s.ID, &s.Name, &s.Version, &s.Status); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// LookupItemsByKeys batch-fetches items matching sku, barcode, qr_token, or template_item_code.
func (r *PostgresRepository) LookupItemsByKeys(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, lowerSKUs, barcodes, qrTokens, templateCodes []string) ([]ItemLookup, error) {
	if len(lowerSKUs) == 0 && len(barcodes) == 0 && len(qrTokens) == 0 && len(templateCodes) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, sku, barcode, qr_token, template_item_code, item_kind, base_unit,
		       default_location_id, min_stock, par_level, currency, asset_status, version, status
		FROM magatzem.items
		WHERE workspace_id = $1
		  AND (
		      (sku IS NOT NULL AND lower(btrim(sku)) = ANY($2))
		      OR (barcode IS NOT NULL AND barcode = ANY($3))
		      OR qr_token = ANY($4)
		      OR (template_item_code IS NOT NULL AND template_item_code = ANY($5))
		  )
	`, workspaceID, nonNilStrings(lowerSKUs), nonNilStrings(barcodes), nonNilStrings(qrTokens), nonNilStrings(templateCodes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ItemLookup
	for rows.Next() {
		var it ItemLookup
		if err := rows.Scan(
			&it.ID, &it.SKU, &it.Barcode, &it.QRToken, &it.TemplateItemCode,
			&it.ItemKind, &it.BaseUnit, &it.DefaultLocationID, &it.MinStock, &it.ParLevel, &it.Currency,
			&it.AssetStatus, &it.Version, &it.Status,
		); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// LookupItemUOMs batch-fetches item UOMs by (item_id, lower(btrim(uom_code))) or barcode.
func (r *PostgresRepository) LookupItemUOMs(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, itemIDs []uuid.UUID, lowerUOMCodes, barcodes []string) ([]ItemUOMLookup, error) {
	if len(itemIDs) == 0 && len(barcodes) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, item_id, uom_code, barcode, factor_to_base, usage_role, version
		FROM magatzem.item_uoms
		WHERE workspace_id = $1
		  AND (
		      (item_id = ANY($2) AND lower(btrim(uom_code)) = ANY($3))
		      OR (barcode IS NOT NULL AND barcode = ANY($4))
		  )
	`, workspaceID, nonNilUUIDs(itemIDs), nonNilStrings(lowerUOMCodes), nonNilStrings(barcodes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ItemUOMLookup
	for rows.Next() {
		var u ItemUOMLookup
		if err := rows.Scan(&u.ID, &u.ItemID, &u.UOMCode, &u.Barcode, &u.FactorToBase, &u.UsageRole, &u.Version); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// LookupRFIDTagsByEPCOrTID batch-fetches rfid_tags by upper(btrim(epc)) or upper(btrim(tid)).
func (r *PostgresRepository) LookupRFIDTagsByEPCOrTID(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, upperEPCs, upperTIDs []string) ([]RFIDTagLookup, error) {
	if len(upperEPCs) == 0 && len(upperTIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, epc, tid, target_type, version, status
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1
		  AND (
		      upper(btrim(epc)) = ANY($2)
		      OR (tid IS NOT NULL AND upper(btrim(tid)) = ANY($3))
		  )
	`, workspaceID, nonNilStrings(upperEPCs), nonNilStrings(upperTIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RFIDTagLookup
	for rows.Next() {
		var tag RFIDTagLookup
		if err := rows.Scan(&tag.ID, &tag.EPC, &tag.TID, &tag.TargetType, &tag.Version, &tag.Status); err != nil {
			return nil, err
		}
		out = append(out, tag)
	}
	return out, rows.Err()
}

// LookupBatches batch-fetches existing batches for item_ids, location_ids, and batch_codes.
func (r *PostgresRepository) LookupBatches(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, itemIDs, locationIDs []uuid.UUID, batchCodes []string) ([]BatchLookup, error) {
	if len(itemIDs) == 0 || len(locationIDs) == 0 || len(batchCodes) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT id, item_id, location_id, batch_code, expires_at, qty_remaining, status, quarantine_reason
		FROM magatzem.batches
		WHERE workspace_id = $1
		  AND item_id = ANY($2)
		  AND location_id = ANY($3)
		  AND batch_code = ANY($4)
	`, workspaceID, itemIDs, locationIDs, batchCodes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []BatchLookup
	for rows.Next() {
		var b BatchLookup
		if err := rows.Scan(&b.ID, &b.ItemID, &b.LocationID, &b.BatchCode, &b.ExpiresAt, &b.QtyRemaining, &b.Status, &b.QuarantineReason); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Unlocked version & upsert-state readers (row locks are acquired strictly inside *Tx services
// in canonical global order to prevent AB-BA deadlocks).

// ReadLocationVersion reads a location's current version without acquiring a row lock.
func (r *PostgresRepository) ReadLocationVersion(ctx context.Context, q db.DBTX, workspaceID, id uuid.UUID) (int, error) {
	return readVersion(ctx, q, `SELECT version FROM magatzem.locations WHERE workspace_id = $1 AND id = $2`, workspaceID, id)
}

// SupplierUpsertState captures unlocked supplier name and version before UpdateTx.
type SupplierUpsertState struct {
	ID      uuid.UUID
	Name    string
	Version int
}

// ReadSupplierForUpsert reads a supplier's current name and version without acquiring a row lock.
func (r *PostgresRepository) ReadSupplierForUpsert(ctx context.Context, q db.DBTX, workspaceID, id uuid.UUID) (SupplierUpsertState, error) {
	var s SupplierUpsertState
	err := q.QueryRow(ctx, `
		SELECT id, name, version
		FROM magatzem.suppliers
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, id).Scan(&s.ID, &s.Name, &s.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return SupplierUpsertState{}, domain.ErrNotFound
	}
	return s, err
}

// ReadItemVersion reads an item's current version without acquiring a row lock.
func (r *PostgresRepository) ReadItemVersion(ctx context.Context, q db.DBTX, workspaceID, id uuid.UUID) (int, error) {
	return readVersion(ctx, q, `SELECT version FROM magatzem.items WHERE workspace_id = $1 AND id = $2`, workspaceID, id)
}

// ReadItemUOMForUpsert reads an item UOM's current version and barcode without acquiring a row lock.
func (r *PostgresRepository) ReadItemUOMForUpsert(ctx context.Context, q db.DBTX, workspaceID, id uuid.UUID) (ItemUOMLookup, error) {
	var u ItemUOMLookup
	err := q.QueryRow(ctx, `
		SELECT id, item_id, uom_code, barcode, factor_to_base, usage_role, version
		FROM magatzem.item_uoms
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, id).Scan(&u.ID, &u.ItemID, &u.UOMCode, &u.Barcode, &u.FactorToBase, &u.UsageRole, &u.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ItemUOMLookup{}, domain.ErrNotFound
	}
	return u, err
}

// RFIDTagUpsertState captures unlocked current target FKs and version before calling rfidSvc.UpdateTx.
type RFIDTagUpsertState struct {
	ID         uuid.UUID
	TargetType string
	ItemID     *uuid.UUID
	ItemUOMID  *uuid.UUID
	BatchID    *uuid.UUID
	LocationID *uuid.UUID
	Version    int
}

// ReadRFIDTagForUpsert reads an RFID tag's current version and target bindings without acquiring a row lock.
func (r *PostgresRepository) ReadRFIDTagForUpsert(ctx context.Context, q db.DBTX, workspaceID, id uuid.UUID) (RFIDTagUpsertState, error) {
	var s RFIDTagUpsertState
	err := q.QueryRow(ctx, `
		SELECT id, target_type, item_id, item_uom_id, batch_id, location_id, version
		FROM magatzem.rfid_tags
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, id).Scan(&s.ID, &s.TargetType, &s.ItemID, &s.ItemUOMID, &s.BatchID, &s.LocationID, &s.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return RFIDTagUpsertState{}, domain.ErrNotFound
	}
	return s, err
}

func readVersion(ctx context.Context, q db.DBTX, query string, workspaceID, id uuid.UUID) (int, error) {
	var v int
	err := q.QueryRow(ctx, query, workspaceID, id).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrNotFound
	}
	return v, err
}

// AppendSyncChange appends a sync_change_log entry with workspace-scoped advisory lock
// matching inventory and rfid repositories (used by invapp.FlushDeferredSyncChanges).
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

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilUUIDs(s []uuid.UUID) []uuid.UUID {
	if s == nil {
		return []uuid.UUID{}
	}
	return s
}

func isUniqueViolation(err error) bool {
	type sqlStater interface {
		SQLState() string
	}
	var st sqlStater
	return errors.As(err, &st) && st.SQLState() == "23505"
}
