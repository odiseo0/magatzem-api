package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// PostgresRepository implements media_assets persistence using caller-supplied db.DBTX.
type PostgresRepository struct{}

// NewPostgresRepository creates a media PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

const mediaColumns = `id, workspace_id, bucket, object_key, purpose, mime_type, byte_size,
	sha256, status, created_by_user_id, confirmed_at, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAsset(s rowScanner) (domain.Asset, error) {
	var a domain.Asset
	err := s.Scan(
		&a.ID,
		&a.WorkspaceID,
		&a.Bucket,
		&a.ObjectKey,
		&a.Purpose,
		&a.MimeType,
		&a.ByteSize,
		&a.SHA256,
		&a.Status,
		&a.CreatedByUserID,
		&a.ConfirmedAt,
		&a.CreatedAt,
		&a.UpdatedAt,
	)
	return a, err
}

// InsertPending inserts a new pending_upload media_assets row inside the caller's transaction.
func (r *PostgresRepository) InsertPending(ctx context.Context, q db.DBTX, asset domain.Asset) (domain.Asset, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.media_assets (
			id, workspace_id, bucket, object_key, purpose, mime_type, byte_size,
			sha256, status, created_by_user_id, confirmed_at, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'pending_upload', $9, NULL, $10, $10)
		RETURNING `+mediaColumns,
		asset.ID,
		asset.WorkspaceID,
		asset.Bucket,
		asset.ObjectKey,
		string(asset.Purpose),
		asset.MimeType,
		asset.ByteSize,
		asset.SHA256,
		asset.CreatedByUserID,
		asset.CreatedAt,
	)
	saved, err := scanAsset(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Asset{}, domain.ErrConflict
		}
		return domain.Asset{}, err
	}
	return saved, nil
}

// GetByID retrieves a media asset strictly scoped to workspaceID.
func (r *PostgresRepository) GetByID(ctx context.Context, q db.DBTX, workspaceID, mediaID uuid.UUID) (domain.Asset, error) {
	row := q.QueryRow(ctx, `
		SELECT `+mediaColumns+`
		FROM magatzem.media_assets
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, mediaID)
	return scanAsset(row)
}

// GetByIDForUpdate locks and retrieves a media asset strictly scoped to workspaceID.
func (r *PostgresRepository) GetByIDForUpdate(ctx context.Context, q db.DBTX, workspaceID, mediaID uuid.UUID) (domain.Asset, error) {
	row := q.QueryRow(ctx, `
		SELECT `+mediaColumns+`
		FROM magatzem.media_assets
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, mediaID)
	return scanAsset(row)
}

// MarkReady transitions a locked media asset from pending_upload to ready.
func (r *PostgresRepository) MarkReady(
	ctx context.Context,
	q db.DBTX,
	workspaceID, mediaID uuid.UUID,
	confirmedAt time.Time,
	byteSize int64,
	mimeType string,
) (domain.Asset, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.media_assets
		SET status = 'ready',
		    byte_size = $3,
		    mime_type = $4,
		    confirmed_at = $5,
		    updated_at = GREATEST(updated_at, $5::timestamptz)
		WHERE workspace_id = $1 AND id = $2 AND status = 'pending_upload'
		RETURNING `+mediaColumns,
		workspaceID, mediaID, byteSize, mimeType, confirmedAt,
	)
	return scanAsset(row)
}

// IsReady checks whether mediaID exists in workspaceID with status = 'ready'.
func (r *PostgresRepository) IsReady(ctx context.Context, q db.DBTX, workspaceID, mediaID uuid.UUID) (bool, error) {
	var ready bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM magatzem.media_assets
			WHERE workspace_id = $1 AND id = $2 AND status = 'ready'
		)
	`, workspaceID, mediaID).Scan(&ready)
	return ready, err
}
