package application

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const (
	defaultPage     = 1
	maxPage         = 1_000_000
	defaultPageSize = 50
	maxPageSize     = 200
)

var (
	readAccessReq = wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryRead,
		IntegrationScope: wsdomain.ScopeInventoryRead,
	}
	useAccessReq = wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryUse,
		IntegrationScope: wsdomain.ScopeInventoryUse,
	}
	manageAccessReq = wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryManage,
		IntegrationScope: wsdomain.ScopeInventoryManage,
	}
)

// AuditRecorder persists audit events inside the caller's database transaction.
type AuditRecorder interface {
	Record(ctx context.Context, q db.DBTX, ev auditrepo.Event) error
}

// WorkspaceAuthorizer verifies live workspace membership permissions or integration scopes inside a DBTX.
type WorkspaceAuthorizer interface {
	AuthorizeTx(ctx context.Context, q db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

// MediaValidator verifies inside the caller's transaction that mediaID exists, is ready in workspaceID,
// and matches one of the allowed purposes when specified.
type MediaValidator interface {
	EnsureReadyMediaWithPurposesTx(ctx context.Context, tx db.DBTX, workspaceID, mediaID uuid.UUID, purposes ...string) error
}

func auditActor(p authdomain.Principal, workspaceID uuid.UUID) (actorUserID, integrationTokenID *uuid.UUID, err error) {
	switch p.Kind {
	case authdomain.PrincipalUser:
		if !domain.IsValidUUIDv7(p.UserID) {
			return nil, nil, fmt.Errorf("%w: authenticated userId must be a valid UUIDv7", domain.ErrValidation)
		}
		id := p.UserID
		return &id, nil, nil
	case authdomain.PrincipalIntegrationToken:
		if !domain.IsValidUUIDv7(p.IntegrationTokenID) || p.WorkspaceID != workspaceID {
			return nil, nil, fmt.Errorf("%w: integration token is not valid for workspace", domain.ErrValidation)
		}
		id := p.IntegrationTokenID
		return nil, &id, nil
	default:
		return nil, nil, fmt.Errorf("%w: authenticated principal is required", domain.ErrValidation)
	}
}

func normalizePagination(page, limit int) (int, int, int, error) {
	if page == 0 {
		page = defaultPage
	}
	if limit == 0 {
		limit = defaultPageSize
	}
	if page < 1 || page > maxPage {
		return 0, 0, 0, fmt.Errorf("%w: page must be between 1 and %d", domain.ErrValidation, maxPage)
	}
	if limit < 1 || limit > maxPageSize {
		return 0, 0, 0, fmt.Errorf("%w: limit must be between 1 and %d", domain.ErrValidation, maxPageSize)
	}
	offset := (page - 1) * limit
	return page, limit, offset, nil
}

func ensureServiceDeps(pool any, repo any, audit AuditRecorder, authorizer WorkspaceAuthorizer) error {
	if pool == nil || repo == nil || audit == nil || authorizer == nil {
		return errors.New("inventory service is misconfigured: nil dependency")
	}
	return nil
}
