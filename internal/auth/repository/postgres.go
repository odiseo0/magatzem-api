package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// PostgresRepository implements auth persistence using db.DBTX without managing transaction boundaries.
type PostgresRepository struct{}

// NewPostgresRepository returns a new auth PostgreSQL repository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

// FindUserByID looks up a user by UUIDv7 primary key.
func (r *PostgresRepository) FindUserByID(ctx context.Context, q db.DBTX, id uuid.UUID) (domain.User, error) {
	var u domain.User
	err := q.QueryRow(ctx, `
		SELECT id, auth_issuer, external_subject, email, full_name, status
		FROM magatzem.users
		WHERE id = $1
	`, id).Scan(&u.ID, &u.AuthIssuer, &u.ExternalSubject, &u.Email, &u.FullName, &u.Status)
	return u, err
}

// FindUserByOIDCSubject looks up a user by its paired Authentik (auth_issuer, external_subject).
func (r *PostgresRepository) FindUserByOIDCSubject(ctx context.Context, q db.DBTX, issuer, subject string) (domain.User, error) {
	var u domain.User
	err := q.QueryRow(ctx, `
		SELECT id, auth_issuer, external_subject, email, full_name, status
		FROM magatzem.users
		WHERE auth_issuer = $1 AND external_subject = $2
	`, issuer, subject).Scan(&u.ID, &u.AuthIssuer, &u.ExternalSubject, &u.Email, &u.FullName, &u.Status)
	return u, err
}

// FindUserByEmailForUpdate locks a user row matching normalized email inside an active transaction.
func (r *PostgresRepository) FindUserByEmailForUpdate(ctx context.Context, q db.DBTX, email string) (domain.User, error) {
	var u domain.User
	err := q.QueryRow(ctx, `
		SELECT id, auth_issuer, external_subject, email, full_name, status
		FROM magatzem.users
		WHERE lower(btrim(email)) = lower(btrim($1))
		FOR UPDATE
	`, email).Scan(&u.ID, &u.AuthIssuer, &u.ExternalSubject, &u.Email, &u.FullName, &u.Status)
	return u, err
}

// BindOIDCSubject binds an existing unlinked active user row to its Authentik (issuer, subject).
func (r *PostgresRepository) BindOIDCSubject(
	ctx context.Context,
	q db.DBTX,
	userID uuid.UUID,
	issuer, subject, fullName string,
	now time.Time,
) error {
	tag, err := q.Exec(ctx, `
		UPDATE magatzem.users
		SET auth_issuer = $2,
		    external_subject = $3,
		    full_name = CASE WHEN btrim($4) <> '' THEN $4 ELSE full_name END,
		    updated_at = GREATEST(updated_at, $5::timestamptz)
		WHERE id = $1 AND external_subject IS NULL
	`, userID, issuer, subject, fullName, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrInvalidToken
	}
	return nil
}

// InsertOIDCUser provisions a local UUIDv7 user row for a first-time Authentik OIDC caller.
func (r *PostgresRepository) InsertOIDCUser(
	ctx context.Context,
	q db.DBTX,
	id uuid.UUID,
	issuer, subject, email, fullName string,
	now time.Time,
) (bool, error) {
	tag, err := q.Exec(ctx, `
		INSERT INTO magatzem.users
			(id, auth_issuer, external_subject, email, password_hash, full_name, status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, NULL, $5, 'active', $6, $6)
		ON CONFLICT DO NOTHING
	`, id, issuer, subject, email, fullName, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ListUserWorkspaces returns active workspace memberships for userID inside active workspaces.
func (r *PostgresRepository) ListUserWorkspaces(ctx context.Context, q db.DBTX, userID uuid.UUID) ([]domain.WorkspaceSummary, error) {
	rows, err := q.Query(ctx, `
		SELECT w.id, w.name, w.time_zone, w.default_currency, w.status,
		       m.role, m.inventory_read, m.inventory_use, m.inventory_manage, m.analytics_read
		FROM magatzem.workspace_members m
		JOIN magatzem.workspaces w ON w.id = m.workspace_id
		WHERE m.user_id = $1
		  AND m.status = 'active'
		  AND w.status = 'active'
		ORDER BY lower(w.name) ASC, w.id ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var workspaces []domain.WorkspaceSummary
	for rows.Next() {
		var ws domain.WorkspaceSummary
		if err := rows.Scan(
			&ws.WorkspaceID, &ws.Name, &ws.TimeZone, &ws.DefaultCurrency, &ws.Status,
			&ws.Role, &ws.InventoryRead, &ws.InventoryUse, &ws.InventoryManage, &ws.AnalyticsRead,
		); err != nil {
			return nil, err
		}
		workspaces = append(workspaces, ws)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if workspaces == nil {
		workspaces = []domain.WorkspaceSummary{}
	}
	return workspaces, nil
}
