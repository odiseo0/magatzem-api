package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/auth/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

const refreshTokenPrefix = "mgz_rt_"

// Service implements authentication use cases with single-transaction boundaries.
type Service struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	jwtSecret  []byte
	accessTTL  time.Duration
	refreshTTL time.Duration
	now        func() time.Time
}

// NewService constructs an auth application Service.
func NewService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	jwtSecret []byte,
	accessTTL, refreshTTL time.Duration,
) *Service {
	secretCopy := append([]byte(nil), jwtSecret...)
	return &Service{
		pool:       pool,
		repo:       repo,
		jwtSecret:  secretCopy,
		accessTTL:  accessTTL,
		refreshTTL: refreshTTL,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// RevokeUserSessions revokes all active refresh tokens for userID inside the caller's transaction.
func (s *Service) RevokeUserSessions(ctx context.Context, tx db.DBTX, userID uuid.UUID, revokedAt time.Time) error {
	return s.repo.RevokeAllUserRefreshTokens(ctx, tx, userID, revokedAt.UTC())
}

// Login authenticates email+password and issues an access/refresh token pair.
func (s *Service) Login(ctx context.Context, email, password string) (domain.TokenPair, error) {
	cleanEmail := strings.TrimSpace(email)
	if cleanEmail == "" || password == "" {
		return domain.TokenPair{}, fmt.Errorf("%w: email and password are required", domain.ErrValidation)
	}
	if len(cleanEmail) > domain.MaxEmailBytes {
		return domain.TokenPair{}, fmt.Errorf("%w: email exceeds maximum length", domain.ErrValidation)
	}
	if len(password) > domain.MaxPasswordBytes {
		return domain.TokenPair{}, fmt.Errorf("%w: password exceeds maximum length", domain.ErrValidation)
	}

	user, err := s.repo.FindUserByEmail(ctx, s.pool, cleanEmail)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Run Argon2id against a dummy hash so unknown-email timing mirrors valid lookups.
			_, _ = domain.VerifyPassword(password, domain.DummyPasswordHash())
			return domain.TokenPair{}, domain.ErrInvalidCredentials
		}
		return domain.TokenPair{}, fmt.Errorf("lookup user: %w", err)
	}

	matched, err := domain.VerifyPassword(password, user.PasswordHash)
	if err != nil || !matched || user.Status != "active" {
		return domain.TokenPair{}, domain.ErrInvalidCredentials
	}

	now := s.now().UTC()
	rtID, err := uuid.NewV7()
	if err != nil {
		return domain.TokenPair{}, fmt.Errorf("generate refresh token id: %w", err)
	}
	rawRefresh, hashRefresh, err := domain.GenerateOpaqueToken(refreshTokenPrefix)
	if err != nil {
		return domain.TokenPair{}, err
	}

	accessToken, err := domain.IssueAccessToken(s.jwtSecret, user.ID, s.accessTTL, now)
	if err != nil {
		return domain.TokenPair{}, fmt.Errorf("issue access token: %w", err)
	}

	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		return s.repo.InsertRefreshToken(ctx, tx, domain.RefreshTokenRecord{
			ID:        rtID,
			UserID:    user.ID,
			TokenHash: hashRefresh,
			ExpiresAt: now.Add(s.refreshTTL),
			CreatedAt: now,
		})
	})
	if err != nil {
		return domain.TokenPair{}, fmt.Errorf("persist refresh token: %w", err)
	}

	return domain.TokenPair{
		AccessToken:  accessToken,
		RefreshToken: rawRefresh,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.accessTTL.Seconds()),
	}, nil
}

// Refresh rotates a valid unrevoked refresh token inside a single transaction and issues a new pair.
func (s *Service) Refresh(ctx context.Context, rawRefreshToken string) (domain.TokenPair, error) {
	cleanToken := strings.TrimSpace(rawRefreshToken)
	if cleanToken == "" {
		return domain.TokenPair{}, fmt.Errorf("%w: refreshToken is required", domain.ErrValidation)
	}
	if len(cleanToken) > domain.MaxBearerTokenBytes {
		return domain.TokenPair{}, fmt.Errorf("%w: refreshToken exceeds maximum length", domain.ErrValidation)
	}

	now := s.now().UTC()
	tokenHash := domain.SHA256Hex(cleanToken)

	newID, err := uuid.NewV7()
	if err != nil {
		return domain.TokenPair{}, fmt.Errorf("generate refresh token id: %w", err)
	}
	newRaw, newHash, err := domain.GenerateOpaqueToken(refreshTokenPrefix)
	if err != nil {
		return domain.TokenPair{}, err
	}

	var (
		accessToken    string
		replayDetected bool
	)
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		rt, err := s.repo.GetRefreshTokenForUpdate(ctx, tx, tokenHash)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrInvalidToken
			}
			return fmt.Errorf("lock refresh token: %w", err)
		}
		if rt.RevokedAt != nil {
			// RFC 9700 replay defense: revoke all active sessions for the user and commit before rejecting.
			if err := s.repo.RevokeAllUserRefreshTokens(ctx, tx, rt.UserID, now); err != nil {
				return fmt.Errorf("revoke user refresh tokens on replay: %w", err)
			}
			replayDetected = true
			return nil
		}
		if !now.Before(rt.ExpiresAt) {
			return domain.ErrInvalidToken
		}

		user, err := s.repo.FindUserByID(ctx, tx, rt.UserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrInvalidToken
			}
			return fmt.Errorf("lookup user: %w", err)
		}
		if user.Status != "active" {
			return domain.ErrInvalidToken
		}

		// Issue access JWT before committing so a signing error rolls back without burning the old refresh token.
		accessToken, err = domain.IssueAccessToken(s.jwtSecret, rt.UserID, s.accessTTL, now)
		if err != nil {
			return fmt.Errorf("issue access token: %w", err)
		}

		revoked, err := s.repo.RevokeRefreshToken(ctx, tx, rt.ID, now)
		if err != nil {
			return fmt.Errorf("revoke refresh token: %w", err)
		}
		if !revoked {
			return domain.ErrInvalidToken
		}

		if err := s.repo.InsertRefreshToken(ctx, tx, domain.RefreshTokenRecord{
			ID:            newID,
			UserID:        rt.UserID,
			TokenHash:     newHash,
			RotatedFromID: &rt.ID,
			ExpiresAt:     now.Add(s.refreshTTL),
			CreatedAt:     now,
		}); err != nil {
			return fmt.Errorf("insert rotated refresh token: %w", err)
		}

		return nil
	})
	if err != nil {
		return domain.TokenPair{}, err
	}
	if replayDetected {
		return domain.TokenPair{}, domain.ErrInvalidToken
	}

	return domain.TokenPair{
		AccessToken:  accessToken,
		RefreshToken: newRaw,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.accessTTL.Seconds()),
	}, nil
}

// AuthenticateBearer validates a bearer token as either an integration_token (SHA-256) or a user JWT.
func (s *Service) AuthenticateBearer(ctx context.Context, rawToken string) (domain.Principal, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" || len(token) > domain.MaxBearerTokenBytes {
		return domain.Principal{}, domain.ErrInvalidToken
	}

	now := s.now().UTC()
	if strings.HasPrefix(token, "mgz_it_") || strings.Count(token, ".") != 2 {
		tokenHash := domain.SHA256Hex(token)
		rec, err := s.repo.FindActiveIntegrationTokenByHash(ctx, s.pool, tokenHash, now)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.Principal{}, domain.ErrInvalidToken
			}
			return domain.Principal{}, fmt.Errorf("lookup integration token: %w", err)
		}
		if rec.LastUsedAt == nil || !now.Add(-time.Minute).Before(*rec.LastUsedAt) {
			if err := s.repo.TouchIntegrationTokenLastUsed(ctx, s.pool, rec.ID, now); err != nil {
				return domain.Principal{}, fmt.Errorf("touch integration token last_used_at: %w", err)
			}
		}
		return domain.Principal{
			Kind:               domain.PrincipalIntegrationToken,
			IntegrationTokenID: rec.ID,
			WorkspaceID:        rec.WorkspaceID,
			Scopes:             rec.Scopes,
		}, nil
	}

	userID, err := domain.VerifyAccessToken(s.jwtSecret, token, now)
	if err != nil {
		return domain.Principal{}, domain.ErrInvalidToken
	}
	user, err := s.repo.FindUserByID(ctx, s.pool, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Principal{}, domain.ErrInvalidToken
		}
		return domain.Principal{}, fmt.Errorf("lookup user for jwt: %w", err)
	}
	if user.Status != "active" {
		return domain.Principal{}, domain.ErrInvalidToken
	}

	return domain.Principal{
		Kind:   domain.PrincipalUser,
		UserID: user.ID,
	}, nil
}
