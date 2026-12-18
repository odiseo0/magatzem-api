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
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// CreateIncidentInput holds parameters for reporting a rapid floor/dock/RFID incident.
type CreateIncidentInput struct {
	ID             *uuid.UUID
	IncidentType   domain.IncidentType
	ItemID         *uuid.UUID
	LocationID     *uuid.UUID
	RestockOrderID *uuid.UUID
	BatchID        *uuid.UUID
	ScanSessionID  *uuid.UUID
	UnknownEPC     *string
	PhotoMediaID   *uuid.UUID
	Notes          *string
}

// ListIncidentsInput configures paginated incident listing.
type ListIncidentsInput struct {
	Status       *domain.IncidentStatus
	IncidentType *domain.IncidentType
	Page         int
	Limit        int
}

// ListIncidentsResult carries paginated incidents.
type ListIncidentsResult struct {
	Items []domain.Incident `json:"items"`
	Total int               `json:"total"`
	Page  int               `json:"page"`
	Limit int               `json:"limit"`
}

// ResolveIncidentInput holds parameters for resolving or dismissing an open incident.
type ResolveIncidentInput struct {
	Status domain.IncidentStatus
	Notes  *string
}

// IncidentService coordinates rapid incident capture, media confirmation checks, resolution, and sync/audit logs.
type IncidentService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	media      MediaValidator
	now        func() time.Time
}

// NewIncidentService constructs an IncidentService.
func NewIncidentService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *IncidentService {
	return &IncidentService{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *IncidentService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// WithMediaValidator injects the narrow MediaValidator used to validate photoMediaId readiness.
func (s *IncidentService) WithMediaValidator(mv MediaValidator) {
	s.media = mv
}

func (s *IncidentService) ensureMediaReadyTx(ctx context.Context, tx db.DBTX, workspaceID, mediaID uuid.UUID) error {
	if s.media != nil {
		return s.media.EnsureReadyMediaWithPurposesTx(ctx, tx, workspaceID, mediaID, "incident_photo", "item_photo")
	}
	ready, err := s.repo.CheckMediaReady(ctx, tx, workspaceID, mediaID, "incident_photo", "item_photo")
	if err != nil {
		return fmt.Errorf("check incident photo media: %w", err)
	}
	if !ready {
		return domain.ErrMediaNotConfirmed
	}
	return nil
}

// Create records a new open incident inside a single transaction.
func (s *IncidentService) Create(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateIncidentInput,
) (domain.Incident, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Incident{}, err
	}
	var out domain.Incident
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		inc, _, err := s.CreateTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return err
		}
		out = inc
		return nil
	})
	if err != nil {
		return domain.Incident{}, err
	}
	return out, nil
}

// CreateTx records a new open incident inside the caller's transaction and returns the sync_change_log seq.
func (s *IncidentService) CreateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateIncidentInput,
) (domain.Incident, int64, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Incident{}, 0, err
	}
	if tx == nil {
		return domain.Incident{}, 0, errors.New("incident transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Incident{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.Incident{}, 0, err
	}

	var incID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.Incident{}, 0, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		incID = *in.ID
	} else {
		incID, err = uuid.NewV7()
		if err != nil {
			return domain.Incident{}, 0, fmt.Errorf("generate incident id: %w", err)
		}
	}

	now := s.now().UTC()
	candidate := domain.Incident{
		ID:             incID,
		WorkspaceID:    workspaceID,
		IncidentType:   in.IncidentType,
		ItemID:         in.ItemID,
		LocationID:     in.LocationID,
		RestockOrderID: in.RestockOrderID,
		BatchID:        in.BatchID,
		ScanSessionID:  in.ScanSessionID,
		UnknownEPC:     in.UnknownEPC,
		PhotoMediaID:   in.PhotoMediaID,
		Notes:          in.Notes,
		Status:         domain.IncidentStatusOpen,
		ActorUserID:    actorUserID,
		CreatedAt:      now,
	}
	if err := domain.ValidateIncident(&candidate); err != nil {
		return domain.Incident{}, 0, err
	}

	req := useAccessReq
	if in.ScanSessionID != nil && in.IncidentType == domain.IncidentUnknownRFIDTag {
		req = wsdomain.AccessRequirement{
			AnyOf: []wsdomain.AccessRequirement{
				useAccessReq,
				{IntegrationScope: wsdomain.ScopeRFIDIngest},
			},
		}
	}
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, req); err != nil {
		return domain.Incident{}, 0, err
	}

	if candidate.PhotoMediaID != nil {
		if err := s.ensureMediaReadyTx(ctx, tx, workspaceID, *candidate.PhotoMediaID); err != nil {
			return domain.Incident{}, 0, err
		}
	}

	saved, err := s.repo.InsertIncident(ctx, tx, candidate)
	if err != nil {
		return domain.Incident{}, 0, err
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "incident.created",
		EntityType:         "incident",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"incidentType": string(saved.IncidentType),
			"status":       string(saved.Status),
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Incident{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "incident", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.Incident{}, 0, fmt.Errorf("append incident sync change: %w", err)
	}

	return saved, seq, nil
}

// List returns paginated incidents inside a repeatable-read snapshot.
func (s *IncidentService) List(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in ListIncidentsInput,
) (ListIncidentsResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return ListIncidentsResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return ListIncidentsResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.Status != nil && !in.Status.Valid() {
		return ListIncidentsResult{}, fmt.Errorf("%w: unsupported incident status %q", domain.ErrValidation, *in.Status)
	}
	if in.IncidentType != nil && !in.IncidentType.Valid() {
		return ListIncidentsResult{}, fmt.Errorf("%w: unsupported incidentType %q", domain.ErrValidation, *in.IncidentType)
	}
	page, limit, offset, err := normalizePagination(in.Page, in.Limit)
	if err != nil {
		return ListIncidentsResult{}, err
	}

	filter := repository.IncidentFilter{
		Status:       in.Status,
		IncidentType: in.IncidentType,
	}
	var out ListIncidentsResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		items, total, err := s.repo.ListIncidents(ctx, tx, workspaceID, filter, limit, offset)
		if err != nil {
			return fmt.Errorf("list incidents: %w", err)
		}
		out = ListIncidentsResult{
			Items: items,
			Total: total,
			Page:  page,
			Limit: limit,
		}
		return nil
	})
	if err != nil {
		return ListIncidentsResult{}, err
	}
	return out, nil
}

// Resolve transitions an open incident to resolved or dismissed inside a single transaction.
func (s *IncidentService) Resolve(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, incidentID uuid.UUID,
	in ResolveIncidentInput,
) (domain.Incident, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Incident{}, err
	}
	var out domain.Incident
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		inc, _, err := s.ResolveTx(ctx, tx, principal, workspaceID, incidentID, in)
		if err != nil {
			return err
		}
		out = inc
		return nil
	})
	if err != nil {
		return domain.Incident{}, err
	}
	return out, nil
}

// ResolveTx transitions an open incident to resolved or dismissed inside the caller's transaction.
func (s *IncidentService) ResolveTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, incidentID uuid.UUID,
	in ResolveIncidentInput,
) (domain.Incident, int64, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Incident{}, 0, err
	}
	if tx == nil {
		return domain.Incident{}, 0, errors.New("incident transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Incident{}, 0, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(incidentID) {
		return domain.Incident{}, 0, fmt.Errorf("%w: incidentId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.Status != domain.IncidentStatusResolved && in.Status != domain.IncidentStatusDismissed {
		return domain.Incident{}, 0, fmt.Errorf("%w: status must be 'resolved' or 'dismissed'", domain.ErrValidation)
	}

	var cleanNotes *string
	if in.Notes != nil {
		trimmed, err := domain.SanitizeText(*in.Notes)
		if err != nil {
			return domain.Incident{}, 0, err
		}
		if len(trimmed) > domain.MaxNotesBytes {
			return domain.Incident{}, 0, fmt.Errorf("%w: notes must be <= %d bytes", domain.ErrValidation, domain.MaxNotesBytes)
		}
		if trimmed != "" {
			cleanNotes = &trimmed
		}
	}

	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.Incident{}, 0, err
	}

	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.Incident{}, 0, err
	}

	current, err := s.repo.GetIncidentForUpdate(ctx, tx, workspaceID, incidentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Incident{}, 0, domain.ErrNotFound
		}
		return domain.Incident{}, 0, fmt.Errorf("lock incident: %w", err)
	}
	if current.Status != domain.IncidentStatusOpen {
		return domain.Incident{}, 0, &domain.RuleError{
			Field:         "status",
			Message:       "Only open incidents can be resolved or dismissed.",
			Unprocessable: true,
		}
	}

	now := s.now().UTC()
	resolved, err := s.repo.ResolveIncident(ctx, tx, workspaceID, incidentID, in.Status, actorUserID, cleanNotes, now)
	if err != nil {
		return domain.Incident{}, 0, fmt.Errorf("resolve incident: %w", err)
	}

	seq, err := emitSyncChange(ctx, tx, s.repo, workspaceID, "inventory", "incident", resolved.ID, "upsert", resolved, now)
	if err != nil {
		return domain.Incident{}, 0, fmt.Errorf("append incident sync change: %w", err)
	}

	entityID := resolved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "incident.resolved",
		EntityType:         "incident",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"status": string(resolved.Status),
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Incident{}, 0, fmt.Errorf("record audit event: %w", err)
	}

	return resolved, seq, nil
}
