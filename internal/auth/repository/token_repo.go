package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// FindActiveIntegrationTokenByHash resolves an active non-expired integration token in an active workspace.
func (r *PostgresRepository) FindActiveIntegrationTokenByHash(
	ctx context.Context,
	q db.DBTX,
	tokenHash string,
	now time.Time,
) (domain.IntegrationTokenRecord, error) {
	var rec domain.IntegrationTokenRecord
	err := q.QueryRow(ctx, `
		SELECT t.id, t.workspace_id, t.token_prefix, t.token_hash, t.scopes, t.status, t.expires_at, t.last_used_at
		FROM magatzem.integration_tokens t
		JOIN magatzem.workspaces w ON w.id = t.workspace_id
		WHERE t.token_hash = $1
		  AND t.status = 'active'
		  AND w.status = 'active'
		  AND (t.expires_at IS NULL OR t.expires_at > $2)
	`, tokenHash, now).Scan(
		&rec.ID,
		&rec.WorkspaceID,
		&rec.TokenPrefix,
		&rec.TokenHash,
		&rec.Scopes,
		&rec.Status,
		&rec.ExpiresAt,
		&rec.LastUsedAt,
	)
	return rec, err
}

// TouchIntegrationTokenLastUsed updates last_used_at at most once per minute to avoid row-lock contention.
func (r *PostgresRepository) TouchIntegrationTokenLastUsed(ctx context.Context, q db.DBTX, id uuid.UUID, usedAt time.Time) error {
	_, err := q.Exec(ctx, `
		UPDATE magatzem.integration_tokens
		SET last_used_at = $2,
		    updated_at = GREATEST(updated_at, $2)
		WHERE id = $1
		  AND status = 'active'
		  AND (last_used_at IS NULL OR last_used_at <= ($2::timestamptz - interval '1 minute'))
	`, id, usedAt)
	return err
}
