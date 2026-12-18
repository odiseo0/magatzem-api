package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/sync/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

var readAccessReq = wsdomain.AccessRequirement{
	HumanPermission:  wsdomain.PermInventoryRead,
	IntegrationScope: wsdomain.ScopeInventoryRead,
}

// WorkspaceAuthorizer verifies live workspace permissions or integration scopes inside a DBTX.
type WorkspaceAuthorizer interface {
	AuthorizeTx(ctx context.Context, q db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

// SyncReadRepository provides consistent snapshot and incremental change-log queries.
type SyncReadRepository interface {
	GetMaxSyncCursor(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, audiences []string) (int64, error)
	ListAllLocations(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.Location, error)
	ListAllSuppliers(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.Supplier, error)
	ListAllItems(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.Item, error)
	ListAllItemUOMs(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.ItemUOM, error)
	ListAllStockBalances(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.StockBalance, error)
	ListAllBatches(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.Batch, error)
	ListChanges(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, audiences []string, cursor int64, limit int) ([]domain.SyncChange, bool, error)
}

// ListChangesInput configures incremental delta polling via GET /v1/sync/changes.
type ListChangesInput struct {
	Cursor   int64
	Limit    int
	Audience string
}

// ReadService serves consistent REPEATABLE READ snapshots and incremental change feeds.
type ReadService struct {
	pool       *pgxpool.Pool
	repo       SyncReadRepository
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewReadService constructs a ReadService.
func NewReadService(pool *pgxpool.Pool, repo SyncReadRepository, authorizer WorkspaceAuthorizer) *ReadService {
	return &ReadService{
		pool:       pool,
		repo:       repo,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *ReadService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Snapshot returns a consistent workspace inventory snapshot and cursor inside a single
// read-only REPEATABLE READ transaction.
// Source: https://www.postgresql.org/docs/16/transaction-iso.html
func (s *ReadService) Snapshot(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) (domain.SyncSnapshot, error) {
	if s.pool == nil || s.repo == nil || s.authorizer == nil {
		return domain.SyncSnapshot{}, errors.New("sync read service is misconfigured: nil dependency")
	}
	if !invdomain.IsValidUUIDv7(workspaceID) {
		return domain.SyncSnapshot{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	now := s.now().UTC()
	var out domain.SyncSnapshot

	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq)
		if err != nil {
			return err
		}
		localToday, err := invdomain.LocalToday(now, wsCtx.TimeZone)
		if err != nil {
			return err
		}

		audiences := audiencesForCaller(principal, wsCtx)
		cursor, err := s.repo.GetMaxSyncCursor(ctx, tx, workspaceID, audiences)
		if err != nil {
			return fmt.Errorf("read sync cursor: %w", err)
		}
		locations, err := s.repo.ListAllLocations(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot locations: %w", err)
		}
		suppliers, err := s.repo.ListAllSuppliers(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot suppliers: %w", err)
		}
		items, err := s.repo.ListAllItems(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot items: %w", err)
		}
		uoms, err := s.repo.ListAllItemUOMs(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot item uoms: %w", err)
		}
		balances, err := s.repo.ListAllStockBalances(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot stock balances: %w", err)
		}
		batches, err := s.repo.ListAllBatches(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot batches: %w", err)
		}
		for i := range batches {
			if expDate, err := invdomain.ParseCivilDate(batches[i].ExpiresAt); err == nil {
				batches[i].ExpiryBand = invdomain.ClassifyExpiryBand(expDate, localToday)
			}
		}

		out = domain.SyncSnapshot{
			Cursor:        cursor,
			GeneratedAt:   now,
			Workspace:     wsCtx,
			Locations:     locations,
			Suppliers:     suppliers,
			Items:         items,
			ItemUOMs:      uoms,
			StockBalances: balances,
			Batches:       batches,
		}
		return nil
	})
	if err != nil {
		return domain.SyncSnapshot{}, err
	}
	return out, nil
}

// Changes returns paginated incremental changes strictly after in.Cursor scoped by workspace and audience.
func (s *ReadService) Changes(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in ListChangesInput,
) (domain.SyncChangesResult, error) {
	if s.pool == nil || s.repo == nil || s.authorizer == nil {
		return domain.SyncChangesResult{}, errors.New("sync read service is misconfigured: nil dependency")
	}
	if !invdomain.IsValidUUIDv7(workspaceID) {
		return domain.SyncChangesResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	limit, cleanAud, err := domain.ValidateChangesQuery(in.Cursor, in.Limit, in.Audience)
	if err != nil {
		return domain.SyncChangesResult{}, err
	}

	var out domain.SyncChangesResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq)
		if err != nil {
			return err
		}

		audiences := audiencesForCaller(principal, wsCtx)
		if cleanAud != "" {
			if cleanAud == domain.AudienceMembers && !canReadMembersAudience(principal, wsCtx) {
				return wsdomain.ErrForbidden
			}
			audiences = []string{cleanAud}
		}

		changes, hasMore, err := s.repo.ListChanges(ctx, tx, workspaceID, audiences, in.Cursor, limit)
		if err != nil {
			return fmt.Errorf("list sync changes: %w", err)
		}
		nextCursor := in.Cursor
		if len(changes) > 0 {
			nextCursor = changes[len(changes)-1].Seq
		}
		out = domain.SyncChangesResult{
			Cursor:     in.Cursor,
			NextCursor: nextCursor,
			HasMore:    hasMore,
			Changes:    changes,
		}
		return nil
	})
	if err != nil {
		return domain.SyncChangesResult{}, err
	}
	return out, nil
}

func canReadMembersAudience(principal authdomain.Principal, wsCtx wsdomain.WorkspaceContext) bool {
	return principal.Kind == authdomain.PrincipalUser && wsCtx.Role == "owner"
}

func audiencesForCaller(principal authdomain.Principal, wsCtx wsdomain.WorkspaceContext) []string {
	if canReadMembersAudience(principal, wsCtx) {
		return []string{domain.AudienceInventory, domain.AudienceMembers}
	}
	return []string{domain.AudienceInventory}
}
