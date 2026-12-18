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

var (
	// ErrForbidden signals that an external integration token attempted a human-only endpoint.
	ErrForbidden = errors.New("forbidden for principal kind")
	// ErrNotFound signals that the requested user record no longer exists.
	ErrNotFound = errors.New("user not found")
)

// OIDCVerifier verifies Authentik-issued OIDC JWTs via Discovery/JWKS and resolves /userinfo on JIT.
type OIDCVerifier interface {
	VerifyToken(ctx context.Context, rawToken string) (domain.OIDCClaims, error)
	FetchUserInfo(ctx context.Context, rawAccessToken, expectedSubject string) (domain.OIDCClaims, error)
}

// Service implements Authentik OIDC JWT verification, JIT user provisioning, and integration token auth.
type Service struct {
	pool      *pgxpool.Pool
	repo      *repository.PostgresRepository
	verifier  OIDCVerifier
	publicCfg domain.AuthPublicConfig
	now       func() time.Time
}

// NewService constructs an auth application Service.
func NewService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	verifier OIDCVerifier,
	publicCfg domain.AuthPublicConfig,
) *Service {
	if strings.TrimSpace(publicCfg.ClientID) == "" {
		publicCfg.ClientID = publicCfg.Audience
	}
	return &Service{
		pool:      pool,
		repo:      repo,
		verifier:  verifier,
		publicCfg: publicCfg,
		now:       func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// PublicConfig returns public Authentik OIDC parameters required by clients.
func (s *Service) PublicConfig() domain.AuthPublicConfig {
	return s.publicCfg
}

// AuthenticateBearer validates either a local SHA-256 integration_token or an Authentik OIDC JWT (with JIT provisioning).
func (s *Service) AuthenticateBearer(ctx context.Context, rawToken string) (domain.Principal, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" || len(token) > domain.MaxBearerTokenBytes {
		return domain.Principal{}, domain.ErrInvalidToken
	}

	now := s.now().UTC()
	if strings.HasPrefix(token, "mgz_it_") {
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
	if strings.Count(token, ".") != 2 {
		return domain.Principal{}, domain.ErrInvalidToken
	}

	if s.verifier == nil {
		return domain.Principal{}, errors.New("oidc verifier is not configured")
	}

	// Verify signature and JWKS strictly outside any open PostgreSQL transaction.
	claims, err := s.verifier.VerifyToken(ctx, token)
	if err != nil {
		return domain.Principal{}, err
	}
	claims, err = domain.NormalizeVerifiedTokenClaims(claims)
	if err != nil {
		return domain.Principal{}, err
	}

	user, err := s.repo.FindUserByOIDCSubject(ctx, s.pool, claims.Issuer, claims.Subject)
	if err == nil {
		if user.Status != "active" {
			return domain.Principal{}, domain.ErrInvalidToken
		}
		return domain.Principal{
			Kind:           domain.PrincipalUser,
			UserID:         user.ID,
			TokenExpiresAt: claims.ExpiresAt,
		}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.Principal{}, fmt.Errorf("lookup oidc user: %w", err)
	}

	// Stock Authentik access_token may omit email/profile claims: fetch /userinfo outside DB transactions on first JIT access.
	if claims.Email == "" {
		uiClaims, uiErr := s.verifier.FetchUserInfo(ctx, token, claims.Subject)
		if uiErr != nil {
			return domain.Principal{}, uiErr
		}
		claims.Email = uiClaims.Email
		claims.EmailVerified = claims.EmailVerified || uiClaims.EmailVerified
		if claims.FullName == "" {
			claims.FullName = uiClaims.FullName
		}
	}
	provClaims, err := domain.NormalizeProvisioningClaims(claims)
	if err != nil {
		return domain.Principal{}, err
	}

	userID, err := s.provisionOIDCUser(ctx, provClaims, now)
	if err != nil {
		return domain.Principal{}, err
	}
	return domain.Principal{
		Kind:           domain.PrincipalUser,
		UserID:         userID,
		TokenExpiresAt: provClaims.ExpiresAt,
	}, nil
}

func (s *Service) provisionOIDCUser(ctx context.Context, claims domain.OIDCClaims, now time.Time) (uuid.UUID, error) {
	newID, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("generate user id: %w", err)
	}

	var resolvedID uuid.UUID
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		u, err := s.repo.FindUserByOIDCSubject(ctx, tx, claims.Issuer, claims.Subject)
		if err == nil {
			if u.Status != "active" {
				return domain.ErrInvalidToken
			}
			resolvedID = u.ID
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lookup oidc user in tx: %w", err)
		}

		existingByEmail, err := s.repo.FindUserByEmailForUpdate(ctx, tx, claims.Email)
		if err == nil {
			// Only bind a verified email onto an active, unlinked local user; never overwrite an existing external identity.
			if !claims.EmailVerified || existingByEmail.Status != "active" || existingByEmail.ExternalSubject != nil {
				return domain.ErrInvalidToken
			}
			if err := s.repo.BindOIDCSubject(ctx, tx, existingByEmail.ID, claims.Issuer, claims.Subject, claims.FullName, now); err != nil {
				return fmt.Errorf("bind oidc subject: %w", err)
			}
			resolvedID = existingByEmail.ID
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lookup email for jit provisioning: %w", err)
		}

		inserted, err := s.repo.InsertOIDCUser(ctx, tx, newID, claims.Issuer, claims.Subject, claims.Email, claims.FullName, now)
		if err != nil {
			return fmt.Errorf("insert oidc user: %w", err)
		}
		if inserted {
			resolvedID = newID
			return nil
		}

		// Handle concurrent JIT provisioning race on the same (issuer, subject).
		raceUser, err := s.repo.FindUserByOIDCSubject(ctx, tx, claims.Issuer, claims.Subject)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrInvalidToken
			}
			return fmt.Errorf("reselect oidc user after conflict: %w", err)
		}
		if raceUser.Status != "active" {
			return domain.ErrInvalidToken
		}
		resolvedID = raceUser.ID
		return nil
	})
	if err != nil {
		return uuid.Nil, err
	}
	return resolvedID, nil
}

// GetProfile returns the authenticated human user's profile and active workspaces inside a repeatable-read snapshot.
func (s *Service) GetProfile(ctx context.Context, principal domain.Principal) (domain.UserProfile, error) {
	if principal.Kind != domain.PrincipalUser || principal.UserID == uuid.Nil {
		return domain.UserProfile{}, ErrForbidden
	}

	var profile domain.UserProfile
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		user, err := s.repo.FindUserByID(ctx, tx, principal.UserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup user profile: %w", err)
		}
		if user.Status != "active" {
			return domain.ErrInvalidToken
		}
		workspaces, err := s.repo.ListUserWorkspaces(ctx, tx, user.ID)
		if err != nil {
			return fmt.Errorf("list user workspaces: %w", err)
		}
		profile = domain.UserProfile{
			UserID:     user.ID,
			Email:      user.Email,
			FullName:   user.FullName,
			Status:     user.Status,
			Workspaces: workspaces,
		}
		return nil
	})
	if err != nil {
		return domain.UserProfile{}, err
	}
	return profile, nil
}
