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
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
	"github.com/odiseo0/magatzem-api/internal/sync/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const (
	snapshotMovementWindowDays = 90
	snapshotMovementLimit      = 2000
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
	ListAllRFIDTags(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]rfiddomain.RFIDTag, error)
	ListRecentMovements(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, since time.Time, limit int) ([]invdomain.Movement, error)
	ListAllRestockOrders(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.RestockOrder, error)
	ListAllRestockOrderItems(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.RestockOrderItem, error)
	ListAllCycleCounts(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.CycleCount, error)
	ListAllIncidents(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) ([]invdomain.Incident, error)
	GetWorkspaceChangeLogBounds(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, audiences []string) (int64, int64, error)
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
		rfidTags, err := s.repo.ListAllRFIDTags(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot rfid tags: %w", err)
		}
		movements, err := s.repo.ListRecentMovements(ctx, tx, workspaceID, now.AddDate(0, 0, -snapshotMovementWindowDays), snapshotMovementLimit)
		if err != nil {
			return fmt.Errorf("list snapshot movements: %w", err)
		}
		restockOrders, err := s.repo.ListAllRestockOrders(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot restock orders: %w", err)
		}
		restockItems, err := s.repo.ListAllRestockOrderItems(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot restock order items: %w", err)
		}
		cycleCounts, err := s.repo.ListAllCycleCounts(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot cycle counts: %w", err)
		}
		incidents, err := s.repo.ListAllIncidents(ctx, tx, workspaceID)
		if err != nil {
			return fmt.Errorf("list snapshot incidents: %w", err)
		}

		out = domain.SyncSnapshot{
			Cursor:            cursor,
			GeneratedAt:       now,
			Workspace:         wsCtx,
			Locations:         locations,
			Suppliers:         suppliers,
			Items:             items,
			ItemUOMs:          uoms,
			StockBalances:     balances,
			Batches:           batches,
			RFIDTags:          rfidTags,
			Movements:         movements,
			RestockOrders:     restockOrders,
			RestockOrderItems: restockItems,
			CycleCounts:       cycleCounts,
			Incidents:         incidents,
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

		callerAudiences := audiencesForCaller(principal, wsCtx)
		audiences := callerAudiences
		if cleanAud != "" {
			if cleanAud == domain.AudienceMembers && !canReadMembersAudience(principal, wsCtx) {
				return wsdomain.ErrForbidden
			}
			audiences = []string{cleanAud}
		}

		minSeq, maxSeq, err := s.repo.GetWorkspaceChangeLogBounds(ctx, tx, workspaceID, callerAudiences)
		if err != nil {
			return fmt.Errorf("read sync changelog bounds: %w", err)
		}
		if in.Cursor > maxSeq || (in.Cursor > 0 && minSeq > 0 && in.Cursor < minSeq) {
			out = domain.SyncChangesResult{
				Cursor:           in.Cursor,
				NextCursor:       maxSeq,
				HasMore:          false,
				RequiresSnapshot: true,
				Changes:          []domain.SyncChange{},
			}
			return nil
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

// LatestCursor returns the current sync cursor visible to principal inside workspaceID,
// re-authorizing workspace membership/permissions on every check.
func (s *ReadService) LatestCursor(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) (int64, error) {
	if s.pool == nil || s.repo == nil || s.authorizer == nil {
		return 0, errors.New("sync read service is misconfigured: nil dependency")
	}
	if !invdomain.IsValidUUIDv7(workspaceID) {
		return 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	var cursor int64
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq)
		if err != nil {
			return err
		}
		audiences := audiencesForCaller(principal, wsCtx)
		cursor, err = s.repo.GetMaxSyncCursor(ctx, tx, workspaceID, audiences)
		return err
	})
	return cursor, err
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
