package application

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/workspaces/domain"
	"github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

const integrationTokenPrefix = "mgz_it_"

// Service implements multi-tenant workspace RBAC, member permissions, and integration token management.
type Service struct {
	pool  *pgxpool.Pool
	repo  *repository.PostgresRepository
	audit *auditrepo.PostgresRepository
	now   func() time.Time
}

// NewService constructs a workspaces application Service.
func NewService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit *auditrepo.PostgresRepository,
) *Service {
	return &Service{
		pool:  pool,
		repo:  repo,
		audit: audit,
		now:   func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Authorize validates live RBAC permissions (or integration scopes) for principal inside workspaceID.
func (s *Service) Authorize(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	req domain.AccessRequirement,
) (domain.WorkspaceContext, error) {
	return s.authorizeWithDB(ctx, s.pool, principal, workspaceID, req)
}

// AuthorizeTx validates live RBAC permissions (or integration scopes) using the caller's transaction/DBTX.
func (s *Service) AuthorizeTx(
	ctx context.Context,
	q db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	req domain.AccessRequirement,
) (domain.WorkspaceContext, error) {
	return s.authorizeWithDB(ctx, q, principal, workspaceID, req)
}

func (s *Service) authorizeWithDB(
	ctx context.Context,
	q db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	req domain.AccessRequirement,
) (domain.WorkspaceContext, error) {
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.WorkspaceContext{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	now := s.now().UTC()
	switch principal.Kind {
	case authdomain.PrincipalIntegrationToken:
		if principal.WorkspaceID != workspaceID {
			return domain.WorkspaceContext{}, domain.ErrForbidden
		}
		if len(req.AnyOf) == 0 && (req.OwnerOnly || req.IntegrationScope == "") {
			return domain.WorkspaceContext{}, domain.ErrForbidden
		}
		wsCtx, scopes, active, err := s.repo.VerifyActiveIntegrationToken(ctx, q, workspaceID, principal.IntegrationTokenID, now)
		if err != nil {
			return domain.WorkspaceContext{}, fmt.Errorf("verify integration token: %w", err)
		}
		if !active || !integrationSatisfiesRequirement(scopes, req) {
			return domain.WorkspaceContext{}, domain.ErrForbidden
		}
		return wsCtx, nil

	case authdomain.PrincipalUser:
		if !domain.IsValidUUIDv7(principal.UserID) {
			return domain.WorkspaceContext{}, domain.ErrForbidden
		}
		wsCtx, err := s.repo.GetActiveWorkspaceContext(ctx, q, workspaceID, principal.UserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.WorkspaceContext{}, domain.ErrForbidden
			}
			return domain.WorkspaceContext{}, fmt.Errorf("lookup workspace membership: %w", err)
		}
		if !userSatisfiesRequirement(wsCtx, req) {
			return domain.WorkspaceContext{}, domain.ErrForbidden
		}
		return wsCtx, nil

	default:
		return domain.WorkspaceContext{}, domain.ErrForbidden
	}
}

func integrationSatisfiesRequirement(scopes []string, req domain.AccessRequirement) bool {
	if len(req.AnyOf) > 0 {
		for _, sub := range req.AnyOf {
			if integrationSatisfiesRequirement(scopes, sub) {
				return true
			}
		}
		return false
	}
	return !req.OwnerOnly && req.IntegrationScope != "" && slices.Contains(scopes, req.IntegrationScope)
}

func userSatisfiesRequirement(wsCtx domain.WorkspaceContext, req domain.AccessRequirement) bool {
	if len(req.AnyOf) > 0 {
		for _, sub := range req.AnyOf {
			if userSatisfiesRequirement(wsCtx, sub) {
				return true
			}
		}
		return false
	}
	if !req.OwnerOnly && req.HumanPermission == "" && req.IntegrationScope != "" {
		return false
	}
	if req.OwnerOnly && wsCtx.Role != "owner" {
		return false
	}
	if req.HumanPermission != "" && !wsCtx.HasPermission(req.HumanPermission) {
		return false
	}
	return true
}

// GetCurrentWorkspace returns the active workspace context for a human member.
func (s *Service) GetCurrentWorkspace(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) (domain.WorkspaceContext, error) {
	return s.Authorize(ctx, principal, workspaceID, domain.AccessRequirement{})
}

// ListMembers lists all members in workspaceID (owner only) inside a repeatable-read snapshot.
func (s *Service) ListMembers(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) ([]domain.Member, error) {
	var members []domain.Member
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizeWithDB(ctx, tx, principal, workspaceID, domain.AccessRequirement{OwnerOnly: true}); err != nil {
			return err
		}
		list, err := s.repo.ListMembers(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list members: %w", err)
		}
		members = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	return members, nil
}

// UpdateMemberPermissions updates a member's granular permissions online-only inside a single transaction.
func (s *Service) UpdateMemberPermissions(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, targetUserID uuid.UUID,
	perms domain.Permissions,
	expectedVersion *int,
) (domain.Member, error) {
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Member{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(targetUserID) {
		return domain.Member{}, fmt.Errorf("%w: userId must be a valid UUIDv7", domain.ErrValidation)
	}
	if err := perms.Validate(); err != nil {
		return domain.Member{}, err
	}
	if expectedVersion != nil && *expectedVersion < 1 {
		return domain.Member{}, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}

	now := s.now().UTC()
	var updated domain.Member
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizeWithDB(ctx, tx, principal, workspaceID, domain.AccessRequirement{OwnerOnly: true}); err != nil {
			return err
		}

		target, err := s.repo.GetMemberForUpdate(ctx, tx, workspaceID, targetUserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lock target member: %w", err)
		}
		if target.Status != "active" {
			return fmt.Errorf("%w: cannot modify permissions of a revoked member", domain.ErrValidation)
		}
		if target.UserStatus != "active" {
			return fmt.Errorf("%w: cannot modify permissions of an inactive user", domain.ErrValidation)
		}
		if target.Role == "owner" && !perms.AllGranted() {
			return fmt.Errorf("%w: owner role must retain all permissions", domain.ErrValidation)
		}
		if expectedVersion != nil && target.Version != *expectedVersion {
			return domain.ErrVersionConflict
		}

		reduced := target.Permissions.IsReducedBy(perms)
		saved, err := s.repo.UpdateMemberPermissions(ctx, tx, workspaceID, targetUserID, perms, now)
		if err != nil {
			return fmt.Errorf("update member permissions: %w", err)
		}
		saved.Email = target.Email
		saved.FullName = target.FullName
		saved.UserStatus = target.UserStatus
		updated = saved

		if _, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "members", "workspace_member", updated.ID, "upsert", updated, now); err != nil {
			return fmt.Errorf("append member sync change: %w", err)
		}

		actorID := principal.UserID
		entityID := updated.ID
		if err := s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &actorID,
			EventType:   "workspace.member_permissions_updated",
			EntityType:  "workspace_member",
			EntityID:    &entityID,
			Metadata: map[string]any{
				"targetUserId":       targetUserID.String(),
				"version":            updated.Version,
				"permissions":        updated.Permissions,
				"permissionsReduced": reduced,
			},
			OccurredAt: now,
		}); err != nil {
			return fmt.Errorf("record audit event: %w", err)
		}
		return nil
	})
	if err != nil {
		return domain.Member{}, err
	}
	return updated, nil
}

// ListIntegrationTokens lists integration token views in workspaceID (owner only) inside a repeatable-read snapshot.
func (s *Service) ListIntegrationTokens(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) ([]domain.IntegrationTokenView, error) {
	var tokens []domain.IntegrationTokenView
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizeWithDB(ctx, tx, principal, workspaceID, domain.AccessRequirement{OwnerOnly: true}); err != nil {
			return err
		}
		list, err := s.repo.ListIntegrationTokens(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list integration tokens: %w", err)
		}
		tokens = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tokens, nil
}

// CreateIntegrationToken issues a new SHA-256 hashed integration token (owner only, online-only).
func (s *Service) CreateIntegrationToken(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	name string,
	scopes []string,
	expiresAt *time.Time,
) (domain.CreatedIntegrationToken, error) {
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.CreatedIntegrationToken{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	cleanName, dedupedScopes, err := domain.ValidateTokenNameAndScopes(name, scopes)
	if err != nil {
		return domain.CreatedIntegrationToken{}, err
	}

	now := s.now().UTC()
	var expUTC *time.Time
	if expiresAt != nil {
		t := expiresAt.UTC()
		if !t.After(now) {
			return domain.CreatedIntegrationToken{}, fmt.Errorf("%w: expiresAt must be in the future", domain.ErrValidation)
		}
		expUTC = &t
	}

	tokenID, err := uuid.NewV7()
	if err != nil {
		return domain.CreatedIntegrationToken{}, fmt.Errorf("generate integration token id: %w", err)
	}
	rawToken, hashHex, err := authdomain.GenerateOpaqueToken(integrationTokenPrefix)
	if err != nil {
		return domain.CreatedIntegrationToken{}, err
	}
	prefix := rawToken
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}

	var created domain.CreatedIntegrationToken
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizeWithDB(ctx, tx, principal, workspaceID, domain.AccessRequirement{OwnerOnly: true}); err != nil {
			return err
		}

		view, err := s.repo.InsertIntegrationToken(
			ctx, tx, workspaceID, tokenID, principal.UserID,
			cleanName, prefix, hashHex, dedupedScopes, expUTC, now,
		)
		if err != nil {
			return fmt.Errorf("insert integration token: %w", err)
		}

		actorID := principal.UserID
		entityID := view.ID
		if err := s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &actorID,
			EventType:   "integration_token.created",
			EntityType:  "integration_token",
			EntityID:    &entityID,
			Metadata: map[string]any{
				"name":   view.Name,
				"scopes": view.Scopes,
			},
			OccurredAt: now,
		}); err != nil {
			return fmt.Errorf("record audit event: %w", err)
		}

		created = domain.CreatedIntegrationToken{
			IntegrationTokenView: view,
			Token:                rawToken,
		}
		return nil
	})
	if err != nil {
		return domain.CreatedIntegrationToken{}, err
	}
	return created, nil
}

// RevokeIntegrationToken revokes tokenID inside workspaceID (owner only, online-only).
func (s *Service) RevokeIntegrationToken(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, tokenID uuid.UUID,
) error {
	if !domain.IsValidUUIDv7(workspaceID) {
		return fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(tokenID) {
		return fmt.Errorf("%w: tokenId must be a valid UUIDv7", domain.ErrValidation)
	}

	now := s.now().UTC()
	return db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizeWithDB(ctx, tx, principal, workspaceID, domain.AccessRequirement{OwnerOnly: true}); err != nil {
			return err
		}

		status, err := s.repo.GetIntegrationTokenStatusForUpdate(ctx, tx, workspaceID, tokenID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lock integration token: %w", err)
		}
		if status == "revoked" {
			return nil
		}

		if err := s.repo.RevokeIntegrationToken(ctx, tx, workspaceID, tokenID, now); err != nil {
			return fmt.Errorf("revoke integration token: %w", err)
		}

		actorID := principal.UserID
		entityID := tokenID
		if err := s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &actorID,
			EventType:   "integration_token.revoked",
			EntityType:  "integration_token",
			EntityID:    &entityID,
			OccurredAt:  now,
		}); err != nil {
			return fmt.Errorf("record audit event: %w", err)
		}
		return nil
	})
}
