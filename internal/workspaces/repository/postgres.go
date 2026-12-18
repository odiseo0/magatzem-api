package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// PostgresRepository implements workspace and RBAC persistence over db.DBTX.
type PostgresRepository struct{}

// NewPostgresRepository creates a workspaces PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

// GetActiveWorkspaceContext resolves an active member's context inside an active workspace.
func (r *PostgresRepository) GetActiveWorkspaceContext(
	ctx context.Context,
	q db.DBTX,
	workspaceID, userID uuid.UUID,
) (domain.WorkspaceContext, error) {
	var c domain.WorkspaceContext
	err := q.QueryRow(ctx, `
		SELECT w.id, w.name, w.time_zone, w.default_currency, w.status,
		       m.role, m.inventory_read, m.inventory_use, m.inventory_manage, m.analytics_read
		FROM magatzem.workspaces w
		JOIN magatzem.workspace_members m ON m.workspace_id = w.id
		JOIN magatzem.users u ON u.id = m.user_id
		WHERE w.id = $1
		  AND m.user_id = $2
		  AND w.status = 'active'
		  AND m.status = 'active'
		  AND u.status = 'active'
	`, workspaceID, userID).Scan(
		&c.WorkspaceID,
		&c.Name,
		&c.TimeZone,
		&c.DefaultCurrency,
		&c.Status,
		&c.Role,
		&c.Permissions.InventoryRead,
		&c.Permissions.InventoryUse,
		&c.Permissions.InventoryManage,
		&c.Permissions.AnalyticsRead,
	)
	return c, err
}

// VerifyActiveIntegrationToken confirms that tokenID belongs to workspaceID and both are active, returning workspace metadata and scopes.
func (r *PostgresRepository) VerifyActiveIntegrationToken(
	ctx context.Context,
	q db.DBTX,
	workspaceID, tokenID uuid.UUID,
	now time.Time,
) (domain.WorkspaceContext, []string, bool, error) {
	var (
		wsCtx  domain.WorkspaceContext
		scopes []string
	)
	err := q.QueryRow(ctx, `
		SELECT w.id, w.name, w.time_zone, w.default_currency, w.status, t.scopes
		FROM magatzem.integration_tokens t
		JOIN magatzem.workspaces w ON w.id = t.workspace_id
		WHERE t.workspace_id = $1
		  AND t.id = $2
		  AND t.status = 'active'
		  AND w.status = 'active'
		  AND (t.expires_at IS NULL OR t.expires_at > $3)
	`, workspaceID, tokenID, now).Scan(
		&wsCtx.WorkspaceID,
		&wsCtx.Name,
		&wsCtx.TimeZone,
		&wsCtx.DefaultCurrency,
		&wsCtx.Status,
		&scopes,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.WorkspaceContext{}, nil, false, nil
		}
		return domain.WorkspaceContext{}, nil, false, err
	}
	wsCtx.Role = "integration"
	wsCtx.Permissions = integrationPermissionsFromScopes(scopes)
	return wsCtx, scopes, true, nil
}

func integrationPermissionsFromScopes(scopes []string) domain.Permissions {
	perms := domain.Permissions{
		InventoryRead:   domain.PermissionNone,
		InventoryUse:    domain.PermissionNone,
		InventoryManage: domain.PermissionNone,
		AnalyticsRead:   domain.PermissionNone,
	}
	for _, s := range scopes {
		switch s {
		case domain.ScopeInventoryRead:
			perms.InventoryRead = domain.PermissionGranted
		case domain.ScopeInventoryUse:
			perms.InventoryUse = domain.PermissionGranted
		case domain.ScopeInventoryManage:
			perms.InventoryManage = domain.PermissionGranted
		}
	}
	return perms
}

// ListMembers returns all members of workspaceID ordered deterministically.
func (r *PostgresRepository) ListMembers(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]domain.Member, error) {
	rows, err := q.Query(ctx, `
		SELECT m.id, m.workspace_id, m.user_id, u.email, u.full_name, u.status,
		       m.role, m.inventory_read, m.inventory_use, m.inventory_manage, m.analytics_read,
		       m.status, m.version, m.created_at, m.updated_at
		FROM magatzem.workspace_members m
		JOIN magatzem.users u ON u.id = m.user_id
		WHERE m.workspace_id = $1
		ORDER BY m.role DESC, lower(u.full_name) ASC, m.id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []domain.Member
	for rows.Next() {
		var m domain.Member
		if err := rows.Scan(
			&m.ID, &m.WorkspaceID, &m.UserID, &m.Email, &m.FullName, &m.UserStatus,
			&m.Role, &m.Permissions.InventoryRead, &m.Permissions.InventoryUse,
			&m.Permissions.InventoryManage, &m.Permissions.AnalyticsRead,
			&m.Status, &m.Version, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if members == nil {
		members = []domain.Member{}
	}
	return members, nil
}

// GetMemberForUpdate locks a workspace_members row for update inside the active transaction.
func (r *PostgresRepository) GetMemberForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, userID uuid.UUID,
) (domain.Member, error) {
	var m domain.Member
	err := q.QueryRow(ctx, `
		SELECT m.id, m.workspace_id, m.user_id, u.email, u.full_name, u.status,
		       m.role, m.inventory_read, m.inventory_use, m.inventory_manage, m.analytics_read,
		       m.status, m.version, m.created_at, m.updated_at
		FROM magatzem.workspace_members m
		JOIN magatzem.users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2
		FOR UPDATE OF m
	`, workspaceID, userID).Scan(
		&m.ID, &m.WorkspaceID, &m.UserID, &m.Email, &m.FullName, &m.UserStatus,
		&m.Role, &m.Permissions.InventoryRead, &m.Permissions.InventoryUse,
		&m.Permissions.InventoryManage, &m.Permissions.AnalyticsRead,
		&m.Status, &m.Version, &m.CreatedAt, &m.UpdatedAt,
	)
	return m, err
}

// UpdateMemberPermissions persists updated permissions and increments version.
func (r *PostgresRepository) UpdateMemberPermissions(
	ctx context.Context,
	q db.DBTX,
	workspaceID, userID uuid.UUID,
	perms domain.Permissions,
	now time.Time,
) (domain.Member, error) {
	var m domain.Member
	err := q.QueryRow(ctx, `
		UPDATE magatzem.workspace_members
		SET inventory_read = $3,
		    inventory_use = $4,
		    inventory_manage = $5,
		    analytics_read = $6,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $7::timestamptz)
		WHERE workspace_id = $1 AND user_id = $2
		RETURNING id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read, status, version, created_at, updated_at
	`, workspaceID, userID, perms.InventoryRead, perms.InventoryUse, perms.InventoryManage, perms.AnalyticsRead, now).Scan(
		&m.ID, &m.WorkspaceID, &m.UserID, &m.Role,
		&m.Permissions.InventoryRead, &m.Permissions.InventoryUse,
		&m.Permissions.InventoryManage, &m.Permissions.AnalyticsRead,
		&m.Status, &m.Version, &m.CreatedAt, &m.UpdatedAt,
	)
	return m, err
}

// AppendSyncChange records a workspace/member sync_change_log entry inside the active transaction.
// Acquires the same workspace advisory lock as inventory AppendSyncChange so bigserial seq
// strictly matches COMMIT order across audiences.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#ADVISORY-LOCKS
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

// ListIntegrationTokens returns non-secret integration token metadata for workspaceID.
func (r *PostgresRepository) ListIntegrationTokens(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]domain.IntegrationTokenView, error) {
	rows, err := q.Query(ctx, `
		SELECT id, workspace_id, name, token_prefix, scopes, status, expires_at, last_used_at, created_by_user_id, created_at, updated_at
		FROM magatzem.integration_tokens
		WHERE workspace_id = $1
		ORDER BY created_at DESC, id DESC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tokens []domain.IntegrationTokenView
	for rows.Next() {
		var t domain.IntegrationTokenView
		if err := rows.Scan(
			&t.ID, &t.WorkspaceID, &t.Name, &t.TokenPrefix, &t.Scopes, &t.Status,
			&t.ExpiresAt, &t.LastUsedAt, &t.CreatedByUserID, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, err
		}
		tokens = append(tokens, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if tokens == nil {
		tokens = []domain.IntegrationTokenView{}
	}
	return tokens, nil
}

// InsertIntegrationToken inserts a new SHA-256 hashed integration token and returns its safe view.
func (r *PostgresRepository) InsertIntegrationToken(
	ctx context.Context,
	q db.DBTX,
	workspaceID, id, createdByUserID uuid.UUID,
	name, prefix, hash string,
	scopes []string,
	expiresAt *time.Time,
	now time.Time,
) (domain.IntegrationTokenView, error) {
	var t domain.IntegrationTokenView
	err := q.QueryRow(ctx, `
		INSERT INTO magatzem.integration_tokens
			(id, workspace_id, name, token_prefix, token_hash, scopes, status, expires_at, created_by_user_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'active', $7, $8, $9, $9)
		RETURNING id, workspace_id, name, token_prefix, scopes, status, expires_at, last_used_at, created_by_user_id, created_at, updated_at
	`, id, workspaceID, name, prefix, hash, scopes, expiresAt, createdByUserID, now).Scan(
		&t.ID, &t.WorkspaceID, &t.Name, &t.TokenPrefix, &t.Scopes, &t.Status,
		&t.ExpiresAt, &t.LastUsedAt, &t.CreatedByUserID, &t.CreatedAt, &t.UpdatedAt,
	)
	return t, err
}

// GetIntegrationTokenStatusForUpdate locks the token row scoped by workspaceID.
func (r *PostgresRepository) GetIntegrationTokenStatusForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, tokenID uuid.UUID,
) (string, error) {
	var status string
	err := q.QueryRow(ctx, `
		SELECT status
		FROM magatzem.integration_tokens
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, tokenID).Scan(&status)
	return status, err
}

// RevokeIntegrationToken sets status='revoked' for tokenID in workspaceID.
func (r *PostgresRepository) RevokeIntegrationToken(
	ctx context.Context,
	q db.DBTX,
	workspaceID, tokenID uuid.UUID,
	now time.Time,
) error {
	_, err := q.Exec(ctx, `
		UPDATE magatzem.integration_tokens
		SET status = 'revoked',
		    updated_at = GREATEST(updated_at, $3::timestamptz)
		WHERE workspace_id = $1 AND id = $2
	`, workspaceID, tokenID, now)
	return err
}
