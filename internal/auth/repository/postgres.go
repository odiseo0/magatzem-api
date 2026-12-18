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

// FindUserByEmail looks up a user by normalized email.
func (r *PostgresRepository) FindUserByEmail(ctx context.Context, q db.DBTX, email string) (domain.User, error) {
	var u domain.User
	err := q.QueryRow(ctx, `
		SELECT id, email, password_hash, full_name, status
		FROM magatzem.users
		WHERE lower(btrim(email)) = lower(btrim($1))
	`, email).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.FullName, &u.Status)
	return u, err
}

// FindUserByID looks up a user by UUIDv7 primary key.
func (r *PostgresRepository) FindUserByID(ctx context.Context, q db.DBTX, id uuid.UUID) (domain.User, error) {
	var u domain.User
	err := q.QueryRow(ctx, `
		SELECT id, email, password_hash, full_name, status
		FROM magatzem.users
		WHERE id = $1
	`, id).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.FullName, &u.Status)
	return u, err
}

// InsertRefreshToken stores a newly issued refresh token hash.
func (r *PostgresRepository) InsertRefreshToken(ctx context.Context, q db.DBTX, rt domain.RefreshTokenRecord) error {
	_, err := q.Exec(ctx, `
		INSERT INTO magatzem.refresh_tokens (id, user_id, token_hash, rotated_from_id, expires_at, revoked_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, rt.ID, rt.UserID, rt.TokenHash, rt.RotatedFromID, rt.ExpiresAt, rt.RevokedAt, rt.CreatedAt)
	return err
}

// GetRefreshTokenForUpdate locks and returns the refresh token matching tokenHash.
func (r *PostgresRepository) GetRefreshTokenForUpdate(ctx context.Context, q db.DBTX, tokenHash string) (domain.RefreshTokenRecord, error) {
	var rt domain.RefreshTokenRecord
	err := q.QueryRow(ctx, `
		SELECT id, user_id, token_hash, rotated_from_id, expires_at, revoked_at, created_at
		FROM magatzem.refresh_tokens
		WHERE token_hash = $1
		FOR UPDATE
	`, tokenHash).Scan(&rt.ID, &rt.UserID, &rt.TokenHash, &rt.RotatedFromID, &rt.ExpiresAt, &rt.RevokedAt, &rt.CreatedAt)
	return rt, err
}

// RevokeRefreshToken marks an active refresh token as revoked and reports whether a row was updated.
func (r *PostgresRepository) RevokeRefreshToken(ctx context.Context, q db.DBTX, id uuid.UUID, revokedAt time.Time) (bool, error) {
	tag, err := q.Exec(ctx, `
		UPDATE magatzem.refresh_tokens
		SET revoked_at = $2
		WHERE id = $1 AND revoked_at IS NULL
	`, id, revokedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RevokeAllUserRefreshTokens revokes every active refresh token for userID (RFC 9700 replay defense).
func (r *PostgresRepository) RevokeAllUserRefreshTokens(ctx context.Context, q db.DBTX, userID uuid.UUID, revokedAt time.Time) error {
	_, err := q.Exec(ctx, `
		UPDATE magatzem.refresh_tokens
		SET revoked_at = $2
		WHERE user_id = $1 AND revoked_at IS NULL
	`, userID, revokedAt)
	return err
}
