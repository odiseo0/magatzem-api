package application

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/odiseo0/magatzem-api/internal/analytics/domain"
	"github.com/odiseo0/magatzem-api/internal/analytics/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// AnalyticsReadAccess requires human analytics_read permission (integration tokens are excluded).
var AnalyticsReadAccess = wsdomain.AccessRequirement{
	HumanPermission: wsdomain.PermAnalyticsRead,
}

// WorkspaceAuthorizer verifies live workspace permissions inside a DBTX.
type WorkspaceAuthorizer interface {
	AuthorizeTx(ctx context.Context, q db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

// AnalyticsRepository defines read-only queries consumed by the analytics application service.
type AnalyticsRepository interface {
	ListActiveItemSnapshots(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, currency string) ([]repository.ActiveItemSnapshot, error)
	AggregateOutflows(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, since time.Time, currency string) (map[uuid.UUID]repository.ItemOutflowAggregate, error)
	ListActiveItemsWithRecentActivity90d(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, since time.Time) (map[uuid.UUID]bool, error)
}

// Service computes weekly executive KPIs, ABC Pareto classification, and ROP/EOQ recommendations.
type Service struct {
	pool       *pgxpool.Pool
	repo       AnalyticsRepository
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewService constructs an analytics application Service.
func NewService(pool *pgxpool.Pool, repo AnalyticsRepository, authorizer WorkspaceAuthorizer) *Service {
	return &Service{
		pool:       pool,
		repo:       repo,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

func (s *Service) ensureDeps() error {
	if s.pool == nil || s.repo == nil || s.authorizer == nil {
		return errors.New("analytics service is misconfigured: nil dependency")
	}
	return nil
}

// WeeklyKPIs returns the 4 Monday executive KPIs and costCoveragePct inside a repeatable-read snapshot.
func (s *Service) WeeklyKPIs(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) (domain.WeeklyKPIs, error) {
	if err := s.ensureDeps(); err != nil {
		return domain.WeeklyKPIs{}, err
	}
	if !wsdomain.IsValidUUIDv7(workspaceID) {
		return domain.WeeklyKPIs{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	const windowDays = 90
	since := s.now().UTC().AddDate(0, 0, -windowDays)
	var out domain.WeeklyKPIs

	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, AnalyticsReadAccess)
		if err != nil {
			return err
		}
		items, err := s.repo.ListActiveItemSnapshots(ctx, tx, workspaceID, wsCtx.DefaultCurrency)
		if err != nil {
			return fmt.Errorf("list active items: %w", err)
		}
		outflows, err := s.repo.AggregateOutflows(ctx, tx, workspaceID, since, wsCtx.DefaultCurrency)
		if err != nil {
			return fmt.Errorf("aggregate outflows: %w", err)
		}
		recentActive, err := s.repo.ListActiveItemsWithRecentActivity90d(ctx, tx, workspaceID, since)
		if err != nil {
			return fmt.Errorf("list recent item activity: %w", err)
		}

		var (
			itemsWithCost  int
			invValueCents  = new(big.Int)
			cogsCents      = new(big.Int)
			marginCents    = new(big.Int)
			hasGMROIData   bool
			deadStockCount int
			deadStockCents = new(big.Int)
			abcInputs      = make([]domain.ABCSKUInput, 0, len(items))
		)

		for _, it := range items {
			var unitCostCents *big.Int
			if it.LastUnitCost != nil {
				c, err := domain.ParseBigCents(*it.LastUnitCost)
				if err != nil {
					return err
				}
				unitCostCents = c
				itemsWithCost++
			}
			var lineValue *big.Int
			if unitCostCents != nil && it.CurrentQty > 0 {
				lineValue = new(big.Int).Mul(big.NewInt(it.CurrentQty), unitCostCents)
				invValueCents.Add(invValueCents, lineValue)
			}
			if it.CurrentQty > 0 && !recentActive[it.ItemID] {
				deadStockCount++
				if lineValue != nil {
					deadStockCents.Add(deadStockCents, lineValue)
				}
			}

			agg := outflows[it.ItemID]
			valCents := new(big.Int)
			if agg.ConsumptionValue != "" {
				c, err := domain.ParseBigCents(agg.ConsumptionValue)
				if err != nil {
					return err
				}
				valCents = c
			}
			if agg.COGSValue != "" {
				c, err := domain.ParseBigCents(agg.COGSValue)
				if err != nil {
					return err
				}
				cogsCents.Add(cogsCents, c)
			}
			if agg.GrossMarginValue != "" {
				c, err := domain.ParseBigCents(agg.GrossMarginValue)
				if err != nil {
					return err
				}
				marginCents.Add(marginCents, c)
			}
			if agg.HasGMROIPairs {
				hasGMROIData = true
			}

			abcInputs = append(abcInputs, domain.ABCSKUInput{
				ItemID:                it.ItemID,
				SKU:                   it.SKU,
				Name:                  it.Name,
				Category:              it.Category,
				TotalOutflowQty:       agg.TotalOutflowQty,
				ConsumptionValueCents: valCents,
				CurrentQty:            it.CurrentQty,
				MinStock:              it.MinStock,
			})
		}

		out, err = domain.ComputeWeeklyKPIs(domain.WeeklyKPIsInput{
			Currency:               wsCtx.DefaultCurrency,
			WindowDays:             windowDays,
			TotalActiveItems:       len(items),
			ItemsWithCostCount:     itemsWithCost,
			InventoryValueCents:    invValueCents,
			WindowCOGSCents:        cogsCents,
			WindowGrossMarginCents: marginCents,
			HasGMROIData:           hasGMROIData,
			DeadStockCount:         deadStockCount,
			DeadStockValueCents:    deadStockCents,
			ABCItems:               abcInputs,
		})
		return err
	})
	if err != nil {
		return domain.WeeklyKPIs{}, err
	}
	return out, nil
}

// ABC computes Pareto 80/15/5 SKU classification over windowDays (90 or 180).
func (s *Service) ABC(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	windowDays int,
) (domain.ABCClassificationResult, error) {
	if err := s.ensureDeps(); err != nil {
		return domain.ABCClassificationResult{}, err
	}
	if !wsdomain.IsValidUUIDv7(workspaceID) {
		return domain.ABCClassificationResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if windowDays == 0 {
		windowDays = 90
	}
	if windowDays != 90 && windowDays != 180 {
		return domain.ABCClassificationResult{}, fmt.Errorf("%w: windowDays must be 90 or 180", domain.ErrValidation)
	}

	since := s.now().UTC().AddDate(0, 0, -windowDays)
	var out domain.ABCClassificationResult

	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, AnalyticsReadAccess)
		if err != nil {
			return err
		}
		items, err := s.repo.ListActiveItemSnapshots(ctx, tx, workspaceID, wsCtx.DefaultCurrency)
		if err != nil {
			return fmt.Errorf("list active items: %w", err)
		}
		outflows, err := s.repo.AggregateOutflows(ctx, tx, workspaceID, since, wsCtx.DefaultCurrency)
		if err != nil {
			return fmt.Errorf("aggregate outflows: %w", err)
		}

		inputs := make([]domain.ABCSKUInput, 0, len(items))
		for _, it := range items {
			agg := outflows[it.ItemID]
			valCents := new(big.Int)
			if agg.ConsumptionValue != "" {
				c, err := domain.ParseBigCents(agg.ConsumptionValue)
				if err != nil {
					return err
				}
				valCents = c
			}
			inputs = append(inputs, domain.ABCSKUInput{
				ItemID:                it.ItemID,
				SKU:                   it.SKU,
				Name:                  it.Name,
				Category:              it.Category,
				TotalOutflowQty:       agg.TotalOutflowQty,
				ConsumptionValueCents: valCents,
				CurrentQty:            it.CurrentQty,
				MinStock:              it.MinStock,
			})
		}

		out, err = domain.ClassifyABC(windowDays, wsCtx.DefaultCurrency, inputs)
		return err
	})
	if err != nil {
		return domain.ABCClassificationResult{}, err
	}
	return out, nil
}

// ReplenishmentRecommendations returns ROP and optional EOQ recommendations for active SKUs.
func (s *Service) ReplenishmentRecommendations(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) ([]domain.ReplenishmentRecommendation, error) {
	if err := s.ensureDeps(); err != nil {
		return nil, err
	}
	if !wsdomain.IsValidUUIDv7(workspaceID) {
		return nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	const windowDays = 90
	since := s.now().UTC().AddDate(0, 0, -windowDays)
	var out []domain.ReplenishmentRecommendation

	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, AnalyticsReadAccess)
		if err != nil {
			return err
		}
		items, err := s.repo.ListActiveItemSnapshots(ctx, tx, workspaceID, wsCtx.DefaultCurrency)
		if err != nil {
			return fmt.Errorf("list active items: %w", err)
		}
		outflows, err := s.repo.AggregateOutflows(ctx, tx, workspaceID, since, wsCtx.DefaultCurrency)
		if err != nil {
			return fmt.Errorf("aggregate outflows: %w", err)
		}

		inputs := make([]domain.ReplenishmentItemInput, 0, len(items))
		for _, it := range items {
			var ordPtr, holdPtr *int64
			if it.OrderingCost != nil {
				c, err := domain.ParseCents(*it.OrderingCost)
				if err != nil {
					return err
				}
				ordPtr = &c
			}
			if it.HoldingCostAnnual != nil {
				c, err := domain.ParseCents(*it.HoldingCostAnnual)
				if err != nil {
					return err
				}
				holdPtr = &c
			}

			agg := outflows[it.ItemID]
			inputs = append(inputs, domain.ReplenishmentItemInput{
				ItemID:                 it.ItemID,
				SKU:                    it.SKU,
				Name:                   it.Name,
				Category:               it.Category,
				CurrentMinStock:        it.MinStock,
				CurrentParLevel:        it.ParLevel,
				CurrentQty:             it.CurrentQty,
				TotalOutflowQty:        agg.TotalOutflowQty,
				WindowDays:             windowDays,
				LeadTimeDays:           it.LeadTimeDays,
				SafetyStockDays:        it.SafetyStockDays,
				OrderingCostCents:      ordPtr,
				HoldingCostAnnualCents: holdPtr,
			})
		}

		out = domain.ComputeReplenishmentRecommendations(inputs)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
