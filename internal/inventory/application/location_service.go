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

// ListLocationsInput configures workspace-scoped location listing or tree building.
type ListLocationsInput struct {
	RootOnly     bool
	ParentID     *uuid.UUID
	LocationType *domain.LocationType
	LocationRole *domain.LocationRole
	Status       *domain.RecordStatus
	TreeView     bool
	Page         int
	Limit        int
}

// ListLocationsResult carries paginated flat locations or a nested tree forest.
type ListLocationsResult struct {
	Items []domain.Location
	Tree  []domain.LocationNode
	Total int
	Page  int
	Limit int
}

// CreateLocationInput holds parameters for creating a location inside a workspace.
type CreateLocationInput struct {
	ID           *uuid.UUID
	ParentID     *uuid.UUID
	Name         string
	Code         string
	LocationType domain.LocationType
	LocationRole *domain.LocationRole
	QRToken      *string
	RFIDEPC      *string
	MapX         *string
	MapY         *string
	Status       *domain.RecordStatus
}

// UpdateLocationInput holds optimistic-locking patch fields for an existing location.
type UpdateLocationInput struct {
	ExpectedVersion int
	ParentID        domain.Optional[uuid.UUID]
	Name            domain.Optional[string]
	Code            domain.Optional[string]
	LocationType    domain.Optional[domain.LocationType]
	LocationRole    domain.Optional[domain.LocationRole]
	QRToken         domain.Optional[string]
	RFIDEPC         domain.Optional[string]
	MapX            domain.Optional[string]
	MapY            domain.Optional[string]
	Status          domain.Optional[domain.RecordStatus]
}

// LocationService coordinates location queries, live RBAC, hierarchy validation, sync log, and audit writes.
type LocationService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewLocationService constructs a LocationService.
func NewLocationService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *LocationService {
	return &LocationService{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *LocationService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// List returns locations matching in inside a repeatable-read snapshot with live RBAC authorization.
func (s *LocationService) List(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in ListLocationsInput,
) (ListLocationsResult, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return ListLocationsResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return ListLocationsResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.RootOnly && in.ParentID != nil {
		return ListLocationsResult{}, fmt.Errorf("%w: cannot combine rootOnly with a specific parentId", domain.ErrValidation)
	}
	if in.ParentID != nil && !domain.IsValidUUIDv7(*in.ParentID) {
		return ListLocationsResult{}, fmt.Errorf("%w: parentId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.LocationType != nil && !in.LocationType.Valid() {
		return ListLocationsResult{}, fmt.Errorf("%w: unsupported locationType %q", domain.ErrValidation, *in.LocationType)
	}
	if in.LocationRole != nil && !in.LocationRole.Valid() {
		return ListLocationsResult{}, fmt.Errorf("%w: unsupported locationRole %q", domain.ErrValidation, *in.LocationRole)
	}
	if in.Status != nil && !in.Status.Valid() {
		return ListLocationsResult{}, fmt.Errorf("%w: unsupported status %q", domain.ErrValidation, *in.Status)
	}

	page, limit, offset, err := normalizePagination(in.Page, in.Limit)
	if err != nil {
		return ListLocationsResult{}, err
	}

	filter := repository.LocationFilter{
		RootOnly:     in.RootOnly,
		ParentID:     in.ParentID,
		LocationType: in.LocationType,
		LocationRole: in.LocationRole,
		Status:       in.Status,
	}

	var result ListLocationsResult
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		items, total, err := s.repo.ListLocations(ctx, tx, workspaceID, filter, !in.TreeView, limit, offset)
		if err != nil {
			return fmt.Errorf("list locations: %w", err)
		}
		if in.TreeView {
			result = ListLocationsResult{
				Tree:  buildLocationTree(items),
				Total: total,
			}
			return nil
		}
		result = ListLocationsResult{
			Items: items,
			Total: total,
			Page:  page,
			Limit: limit,
		}
		return nil
	})
	if err != nil {
		return ListLocationsResult{}, err
	}
	return result, nil
}

// Lookup resolves a single active location by qrToken or rfidEpc within workspaceID with live RBAC authorization.
func (s *LocationService) Lookup(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	qrToken, rfidEpc string,
) (domain.Location, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Location{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Location{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	qr, err := domain.SanitizeText(qrToken)
	if err != nil {
		return domain.Location{}, err
	}
	epc, err := domain.SanitizeText(rfidEpc)
	if err != nil {
		return domain.Location{}, err
	}
	if (qr == "" && epc == "") || (qr != "" && epc != "") {
		return domain.Location{}, fmt.Errorf("%w: provide exactly one of qrToken or rfidEpc", domain.ErrValidation)
	}

	var loc domain.Location
	err = db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readAccessReq); err != nil {
			return err
		}
		var lookupErr error
		if qr != "" {
			loc, lookupErr = s.repo.LookupLocationByQRToken(ctx, tx, workspaceID, qr)
		} else {
			loc, lookupErr = s.repo.LookupLocationByRFIDEPC(ctx, tx, workspaceID, epc)
		}
		if lookupErr != nil {
			if errors.Is(lookupErr, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lookup location: %w", lookupErr)
		}
		return nil
	})
	if err != nil {
		return domain.Location{}, err
	}
	return loc, nil
}

// Create creates a location, validating live RBAC, hierarchy depth, sync_change_log, and audit_events in a single tx.
func (s *LocationService) Create(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateLocationInput,
) (domain.Location, error) {
	candidate, actorUserID, integrationTokenID, err := s.prepareCreateLocation(principal, workspaceID, in)
	if err != nil {
		return domain.Location{}, err
	}

	now := s.now().UTC()
	var created domain.Location
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execCreateLocationTx(ctx, tx, principal, workspaceID, candidate, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		created = saved
		return nil
	})
	if err != nil {
		return domain.Location{}, err
	}
	return created, nil
}

// CreateTx creates a location inside a caller-supplied transaction and returns its sync_change_log seq.
func (s *LocationService) CreateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateLocationInput,
) (domain.Location, int64, error) {
	if tx == nil {
		return domain.Location{}, 0, errors.New("location transaction is nil")
	}
	candidate, actorUserID, integrationTokenID, err := s.prepareCreateLocation(principal, workspaceID, in)
	if err != nil {
		return domain.Location{}, 0, err
	}
	return s.execCreateLocationTx(ctx, tx, principal, workspaceID, candidate, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *LocationService) prepareCreateLocation(
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateLocationInput,
) (domain.Location, *uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return domain.Location{}, nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Location{}, nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.Location{}, nil, nil, err
	}

	var locID uuid.UUID
	if in.ID != nil {
		if !domain.IsValidUUIDv7(*in.ID) {
			return domain.Location{}, nil, nil, fmt.Errorf("%w: id must be a valid UUIDv7", domain.ErrValidation)
		}
		locID = *in.ID
	} else {
		locID, err = uuid.NewV7()
		if err != nil {
			return domain.Location{}, nil, nil, fmt.Errorf("generate location id: %w", err)
		}
	}

	role := domain.LocationRoleReserve
	if in.LocationRole != nil {
		role = *in.LocationRole
	}
	status := domain.StatusActive
	if in.Status != nil {
		status = *in.Status
	}

	var qrToken string
	if in.QRToken != nil {
		qrToken = *in.QRToken
	} else {
		qrToken, err = domain.GenerateLocationQRToken()
		if err != nil {
			return domain.Location{}, nil, nil, err
		}
	}

	candidate := domain.Location{
		ID:           locID,
		WorkspaceID:  workspaceID,
		ParentID:     in.ParentID,
		Name:         in.Name,
		Code:         in.Code,
		LocationType: in.LocationType,
		LocationRole: role,
		QRToken:      qrToken,
		RFIDEPC:      in.RFIDEPC,
		MapX:         in.MapX,
		MapY:         in.MapY,
		Status:       status,
	}
	if err := domain.ValidateLocation(&candidate); err != nil {
		return domain.Location{}, nil, nil, err
	}
	return candidate, actorUserID, integrationTokenID, nil
}

func (s *LocationService) execCreateLocationTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	candidate domain.Location,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.Location, int64, error) {
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.Location{}, 0, err
	}

	if candidate.ParentID != nil {
		if err := s.repo.LockLocationHierarchy(ctx, tx, workspaceID); err != nil {
			return domain.Location{}, 0, fmt.Errorf("lock location hierarchy: %w", err)
		}
		parentExists, createsCycle, totalDepth, err := s.repo.CheckLocationParentChain(ctx, tx, workspaceID, *candidate.ParentID, candidate.ID)
		if err != nil {
			return domain.Location{}, 0, fmt.Errorf("verify parent location: %w", err)
		}
		if !parentExists {
			return domain.Location{}, 0, &domain.RuleError{Field: "parentId", Message: "parentId does not exist in workspace.", Unprocessable: true}
		}
		if createsCycle {
			return domain.Location{}, 0, &domain.RuleError{Field: "parentId", Message: "parentId would create a hierarchy cycle.", Unprocessable: true}
		}
		if totalDepth > domain.MaxLocationDepth {
			return domain.Location{}, 0, &domain.RuleError{Field: "parentId", Message: fmt.Sprintf("location hierarchy depth exceeds maximum of %d levels.", domain.MaxLocationDepth), Unprocessable: true}
		}
	}

	saved, err := s.repo.InsertLocation(ctx, tx, candidate, now)
	if err != nil {
		return domain.Location{}, 0, err
	}

	seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "location", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.Location{}, 0, fmt.Errorf("append location sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "location.created",
		EntityType:         "location",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"code":         saved.Code,
			"locationType": string(saved.LocationType),
			"version":      saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Location{}, 0, fmt.Errorf("record audit event: %w", err)
	}
	return saved, seq, nil
}

// Update modifies a location with live RBAC, optimistic locking (expectedVersion), cycle/depth prevention, sync log, and audit.
func (s *LocationService) Update(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, locationID uuid.UUID,
	in UpdateLocationInput,
) (domain.Location, error) {
	actorUserID, integrationTokenID, err := s.prepareUpdateLocation(principal, workspaceID, locationID, in)
	if err != nil {
		return domain.Location{}, err
	}

	now := s.now().UTC()
	var updated domain.Location
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		saved, _, err := s.execUpdateLocationTx(ctx, tx, principal, workspaceID, locationID, in, actorUserID, integrationTokenID, now)
		if err != nil {
			return err
		}
		updated = saved
		return nil
	})
	if err != nil {
		return domain.Location{}, err
	}
	return updated, nil
}

// UpdateTx modifies a location inside a caller-supplied transaction and returns its sync_change_log seq.
func (s *LocationService) UpdateTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, locationID uuid.UUID,
	in UpdateLocationInput,
) (domain.Location, int64, error) {
	if tx == nil {
		return domain.Location{}, 0, errors.New("location transaction is nil")
	}
	actorUserID, integrationTokenID, err := s.prepareUpdateLocation(principal, workspaceID, locationID, in)
	if err != nil {
		return domain.Location{}, 0, err
	}
	return s.execUpdateLocationTx(ctx, tx, principal, workspaceID, locationID, in, actorUserID, integrationTokenID, s.now().UTC())
}

func (s *LocationService) prepareUpdateLocation(
	principal authdomain.Principal,
	workspaceID, locationID uuid.UUID,
	in UpdateLocationInput,
) (*uuid.UUID, *uuid.UUID, error) {
	if err := ensureServiceDeps(s.pool, s.repo, s.audit, s.authorizer); err != nil {
		return nil, nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(locationID) {
		return nil, nil, fmt.Errorf("%w: locationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.ExpectedVersion < 1 {
		return nil, nil, fmt.Errorf("%w: expectedVersion must be >= 1", domain.ErrValidation)
	}
	if !hasLocationPatchField(in) {
		return nil, nil, fmt.Errorf("%w: at least one field must be provided for update", domain.ErrValidation)
	}
	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	if err := validateRequiredPatchStrings(in); err != nil {
		return nil, nil, err
	}
	return actorUserID, integrationTokenID, nil
}

func (s *LocationService) execUpdateLocationTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID, locationID uuid.UUID,
	in UpdateLocationInput,
	actorUserID, integrationTokenID *uuid.UUID,
	now time.Time,
) (domain.Location, int64, error) {
	if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageAccessReq); err != nil {
		return domain.Location{}, 0, err
	}

	reparenting := in.ParentID.Set && in.ParentID.Value != nil
	if reparenting {
		if err := s.repo.LockLocationHierarchy(ctx, tx, workspaceID); err != nil {
			return domain.Location{}, 0, fmt.Errorf("lock location hierarchy: %w", err)
		}
	}

	current, err := s.repo.GetLocationForUpdate(ctx, tx, workspaceID, locationID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Location{}, 0, domain.ErrNotFound
		}
		return domain.Location{}, 0, fmt.Errorf("lock location: %w", err)
	}
	if current.Version != in.ExpectedVersion {
		return domain.Location{}, 0, domain.ErrVersionConflict
	}

	merged := applyLocationPatch(current, in)
	if err := domain.ValidateLocation(&merged); err != nil {
		return domain.Location{}, 0, err
	}

	if merged.ParentID != nil && (current.ParentID == nil || *current.ParentID != *merged.ParentID) {
		parentExists, createsCycle, totalDepth, err := s.repo.CheckLocationParentChain(ctx, tx, workspaceID, *merged.ParentID, merged.ID)
		if err != nil {
			return domain.Location{}, 0, fmt.Errorf("verify location hierarchy: %w", err)
		}
		if !parentExists {
			return domain.Location{}, 0, &domain.RuleError{Field: "parentId", Message: "parentId does not exist in workspace.", Unprocessable: true}
		}
		if createsCycle {
			return domain.Location{}, 0, &domain.RuleError{Field: "parentId", Message: "parentId would create a hierarchy cycle.", Unprocessable: true}
		}
		if totalDepth > domain.MaxLocationDepth {
			return domain.Location{}, 0, &domain.RuleError{Field: "parentId", Message: fmt.Sprintf("location hierarchy depth exceeds maximum of %d levels.", domain.MaxLocationDepth), Unprocessable: true}
		}
	}

	saved, err := s.repo.UpdateLocation(ctx, tx, merged, now)
	if err != nil {
		return domain.Location{}, 0, err
	}

	seq, err := s.repo.AppendSyncChange(ctx, tx, workspaceID, "inventory", "location", saved.ID, "upsert", saved, now)
	if err != nil {
		return domain.Location{}, 0, fmt.Errorf("append location sync change: %w", err)
	}

	entityID := saved.ID
	if err := s.audit.Record(ctx, tx, auditrepo.Event{
		WorkspaceID:        workspaceID,
		ActorUserID:        actorUserID,
		IntegrationTokenID: integrationTokenID,
		EventType:          "location.updated",
		EntityType:         "location",
		EntityID:           &entityID,
		Metadata: map[string]any{
			"code":    saved.Code,
			"status":  string(saved.Status),
			"version": saved.Version,
		},
		OccurredAt: now,
	}); err != nil {
		return domain.Location{}, 0, fmt.Errorf("record audit event: %w", err)
	}
	return saved, seq, nil
}

func hasLocationPatchField(in UpdateLocationInput) bool {
	return in.ParentID.Set ||
		in.Name.Set ||
		in.Code.Set ||
		in.LocationType.Set ||
		in.LocationRole.Set ||
		in.QRToken.Set ||
		in.RFIDEPC.Set ||
		in.MapX.Set ||
		in.MapY.Set ||
		in.Status.Set
}

func validateRequiredPatchStrings(in UpdateLocationInput) error {
	if in.Name.Set && in.Name.Value == nil {
		return fmt.Errorf("%w: name cannot be null", domain.ErrValidation)
	}
	if in.Code.Set && in.Code.Value == nil {
		return fmt.Errorf("%w: code cannot be null", domain.ErrValidation)
	}
	if in.LocationType.Set && in.LocationType.Value == nil {
		return fmt.Errorf("%w: locationType cannot be null", domain.ErrValidation)
	}
	if in.LocationRole.Set && in.LocationRole.Value == nil {
		return fmt.Errorf("%w: locationRole cannot be null", domain.ErrValidation)
	}
	if in.QRToken.Set && in.QRToken.Value == nil {
		return fmt.Errorf("%w: qrToken cannot be null", domain.ErrValidation)
	}
	if in.Status.Set && in.Status.Value == nil {
		return fmt.Errorf("%w: status cannot be null", domain.ErrValidation)
	}
	return nil
}

func applyLocationPatch(cur domain.Location, in UpdateLocationInput) domain.Location {
	next := cur
	if in.ParentID.Set {
		next.ParentID = in.ParentID.Value
	}
	if in.Name.Set && in.Name.Value != nil {
		next.Name = *in.Name.Value
	}
	if in.Code.Set && in.Code.Value != nil {
		next.Code = *in.Code.Value
	}
	if in.LocationType.Set && in.LocationType.Value != nil {
		next.LocationType = *in.LocationType.Value
	}
	if in.LocationRole.Set && in.LocationRole.Value != nil {
		next.LocationRole = *in.LocationRole.Value
	}
	if in.QRToken.Set && in.QRToken.Value != nil {
		next.QRToken = *in.QRToken.Value
	}
	if in.RFIDEPC.Set {
		next.RFIDEPC = in.RFIDEPC.Value
	}
	if in.MapX.Set {
		next.MapX = in.MapX.Value
	}
	if in.MapY.Set {
		next.MapY = in.MapY.Value
	}
	if in.Status.Set && in.Status.Value != nil {
		next.Status = *in.Status.Value
	}
	return next
}

func buildLocationTree(items []domain.Location) []domain.LocationNode {
	if len(items) == 0 {
		return []domain.LocationNode{}
	}
	present := make(map[uuid.UUID]struct{}, len(items))
	childrenByParent := make(map[uuid.UUID][]domain.Location, len(items))
	for _, item := range items {
		present[item.ID] = struct{}{}
	}
	var roots []domain.Location
	for _, item := range items {
		if item.ParentID != nil {
			if _, ok := present[*item.ParentID]; ok {
				childrenByParent[*item.ParentID] = append(childrenByParent[*item.ParentID], item)
				continue
			}
		}
		roots = append(roots, item)
	}

	visited := make(map[uuid.UUID]bool, len(items))
	var buildNode func(loc domain.Location) domain.LocationNode
	buildNode = func(loc domain.Location) domain.LocationNode {
		visited[loc.ID] = true
		kids := childrenByParent[loc.ID]
		childNodes := make([]domain.LocationNode, 0, len(kids))
		for _, k := range kids {
			if visited[k.ID] {
				continue
			}
			childNodes = append(childNodes, buildNode(k))
		}
		return domain.LocationNode{
			Location: loc,
			Children: childNodes,
		}
	}

	forest := make([]domain.LocationNode, 0, len(roots))
	for _, r := range roots {
		if visited[r.ID] {
			continue
		}
		forest = append(forest, buildNode(r))
	}
	return forest
}
