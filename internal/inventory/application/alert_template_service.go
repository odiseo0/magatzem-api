package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// AlertTemplateService serves dashboard alert counts and idempotent starter template seeding.
type AlertTemplateService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewAlertTemplateService constructs an AlertTemplateService.
func NewAlertTemplateService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *AlertTemplateService {
	return &AlertTemplateService{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *AlertTemplateService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// GetAlertsSummary returns the 6 workspace alert counts inside a repeatable-read snapshot.
func (s *AlertTemplateService) GetAlertsSummary(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) (domain.AlertsSummary, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.AlertsSummary{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.AlertsSummary{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	now := s.now().UTC()
	var summary domain.AlertsSummary
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq)
		if err != nil {
			return err
		}
		localToday, err := domain.LocalToday(now, wsCtx.TimeZone)
		if err != nil {
			return err
		}
		summary, err = s.repo.GetAlertsSummary(ctx, tx, workspaceID, localToday.Format(time.DateOnly))
		if err != nil {
			return fmt.Errorf("get alerts summary: %w", err)
		}
		return nil
	})
	if err != nil {
		return domain.AlertsSummary{}, err
	}
	return summary, nil
}

// ApplyTemplate idempotently seeds starter locations, items, and UOMs for profile in a single transaction.
func (s *AlertTemplateService) ApplyTemplate(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	profile string,
) (domain.ApplyTemplateResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.ApplyTemplateResult{}, err
	}
	var out domain.ApplyTemplateResult
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		res, _, err := s.ApplyTemplateTx(ctx, tx, principal, workspaceID, profile)
		if err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		return domain.ApplyTemplateResult{}, err
	}
	return out, nil
}

// ApplyTemplateTx idempotently seeds starter template entities inside a caller-supplied transaction.
func (s *AlertTemplateService) ApplyTemplateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	profile string,
) (domain.ApplyTemplateResult, int64, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.ApplyTemplateResult{}, 0, err
	}
	if tx == nil {
		return domain.ApplyTemplateResult{}, 0, errors.New("template transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.ApplyTemplateResult{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	parsedProfile, err := domain.ParseTemplateProfile(profile)
	if err != nil {
		return domain.ApplyTemplateResult{}, 0, err
	}
	def, err := domain.StarterTemplate(parsedProfile)
	if err != nil {
		return domain.ApplyTemplateResult{}, 0, err
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.ApplyTemplateResult{}, 0, err
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.ApplyTemplateResult{}, 0, err
	}
	if err := s.repo.LockTemplateApply(ctx, tx, workspaceID); err != nil {
		return domain.ApplyTemplateResult{}, 0, fmt.Errorf("lock template apply: %w", err)
	}

	now := s.now().UTC()
	txCtx, collector, ownSync := WithDeferredSyncChanges(ctx)
	result := domain.ApplyTemplateResult{
		Profile:   parsedProfile,
		Locations: []domain.Location{},
		Items:     []domain.ItemWithUOMs{},
	}

	defaultLoc, err := s.repo.GetLocationByCode(ctx, tx, workspaceID, def.DefaultLocation.Code)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return domain.ApplyTemplateResult{}, 0, fmt.Errorf("check default template location: %w", err)
		}
		locID, idErr := uuid.NewV7()
		if idErr != nil {
			return domain.ApplyTemplateResult{}, 0, fmt.Errorf("generate template location id: %w", idErr)
		}
		qr, qrErr := domain.GenerateLocationQRToken()
		if qrErr != nil {
			return domain.ApplyTemplateResult{}, 0, qrErr
		}
		locCandidate := domain.Location{
			ID:           locID,
			WorkspaceID:  workspaceID,
			Name:         def.DefaultLocation.Name,
			Code:         def.DefaultLocation.Code,
			LocationType: def.DefaultLocation.LocationType,
			LocationRole: def.DefaultLocation.LocationRole,
			QRToken:      qr,
			Status:       domain.StatusActive,
		}
		if err := domain.ValidateLocation(&locCandidate); err != nil {
			return domain.ApplyTemplateResult{}, 0, err
		}
		defaultLoc, err = s.repo.InsertLocation(ctx, tx, locCandidate, now)
		if err != nil {
			return domain.ApplyTemplateResult{}, 0, err
		}
		result.DefaultLocationCreated = true
		result.Locations = append(result.Locations, defaultLoc)
		if _, err := emitSyncChange(txCtx, tx, s.repo, workspaceID, "inventory", "location", defaultLoc.ID, "upsert", defaultLoc, now); err != nil {
			return domain.ApplyTemplateResult{}, 0, fmt.Errorf("append template location sync change: %w", err)
		}
	}

	codes := make([]string, len(def.Items))
	for i, spec := range def.Items {
		codes[i] = spec.TemplateItemCode
	}
	existingCodes, err := s.repo.ExistingTemplateItemCodes(ctx, tx, workspaceID, codes)
	if err != nil {
		return domain.ApplyTemplateResult{}, 0, fmt.Errorf("check existing template items: %w", err)
	}

	for _, spec := range def.Items {
		if existingCodes[spec.TemplateItemCode] {
			result.ItemsSkipped++
			continue
		}

		itemID, err := uuid.NewV7()
		if err != nil {
			return domain.ApplyTemplateResult{}, 0, fmt.Errorf("generate template item id: %w", err)
		}
		qrToken, err := domain.GenerateItemQRToken()
		if err != nil {
			return domain.ApplyTemplateResult{}, 0, err
		}
		sku := spec.SKU
		tplCode := spec.TemplateItemCode
		defaultLocID := defaultLoc.ID
		candidate := domain.Item{
			ID:                itemID,
			WorkspaceID:       workspaceID,
			SKU:               &sku,
			QRToken:           qrToken,
			Name:              spec.Name,
			TemplateItemCode:  &tplCode,
			ItemKind:          spec.ItemKind,
			Category:          spec.Category,
			CustomAttributes:  map[string]any{},
			BaseUnit:          spec.BaseUnit,
			MinStock:          spec.MinStock,
			ParLevel:          spec.ParLevel,
			SafetyStockDays:   spec.SafetyStockDays,
			DefaultLocationID: &defaultLocID,
			AssetStatus:       spec.AssetStatus,
			Status:            domain.StatusActive,
		}
		if err := domain.ValidateItem(&candidate); err != nil {
			return domain.ApplyTemplateResult{}, 0, err
		}

		uomInputs := make([]ItemUOMWriteInput, 0, len(spec.UOMs))
		for _, u := range spec.UOMs {
			uomInputs = append(uomInputs, ItemUOMWriteInput{
				UOMCode:      u.UOMCode,
				UOMLabel:     u.UOMLabel,
				FactorToBase: u.FactorToBase,
				UsageRole:    u.UsageRole,
			})
		}
		uomCandidates, err := buildAndValidateUOMs(workspaceID, itemID, uomInputs)
		if err != nil {
			return domain.ApplyTemplateResult{}, 0, err
		}

		savedItem, err := s.repo.InsertItem(ctx, tx, candidate, now)
		if err != nil {
			return domain.ApplyTemplateResult{}, 0, err
		}
		savedUOMs := make([]domain.ItemUOM, 0, len(uomCandidates))
		for _, uc := range uomCandidates {
			savedUOM, err := s.repo.InsertItemUOM(ctx, tx, uc, now)
			if err != nil {
				return domain.ApplyTemplateResult{}, 0, err
			}
			savedUOMs = append(savedUOMs, savedUOM)
		}

		if _, err := emitSyncChange(txCtx, tx, s.repo, workspaceID, "inventory", "item", savedItem.ID, "upsert", savedItem, now); err != nil {
			return domain.ApplyTemplateResult{}, 0, fmt.Errorf("append template item sync change: %w", err)
		}
		for _, u := range savedUOMs {
			if _, err := emitSyncChange(txCtx, tx, s.repo, workspaceID, "inventory", "item_uom", u.ID, "upsert", u, now); err != nil {
				return domain.ApplyTemplateResult{}, 0, fmt.Errorf("append template item_uom sync change: %w", err)
			}
		}

		result.ItemsCreated++
		result.UOMsCreated += len(savedUOMs)
		result.Items = append(result.Items, domain.ItemWithUOMs{
			Item: savedItem,
			UOMs: savedUOMs,
		})
	}

	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "template.applied",
		EntityType:         "workspace",
		EntityID:           &workspaceID,
		Metadata: map[string]any{
			"profile":                string(parsedProfile),
			"defaultLocationCreated": result.DefaultLocationCreated,
			"itemsCreated":           result.ItemsCreated,
			"itemsSkipped":           result.ItemsSkipped,
			"uomsCreated":            result.UOMsCreated,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.ApplyTemplateResult{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	var maxSeq int64
	if ownSync {
		var flushErr error
		maxSeq, flushErr = FlushDeferredSyncChanges(ctx, tx, s.repo, collector)
		if flushErr != nil {
			return domain.ApplyTemplateResult{}, 0, fmt.Errorf("flush template sync changes: %w", flushErr)
		}
	}

	return result, maxSeq, nil
}
