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
	"github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/storage"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

var (
	// PresignUpload requires a human user with inventory_use or inventory_manage.
	uploadAccessReq = wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{
			{HumanPermission: wsdomain.PermInventoryUse},
			{HumanPermission: wsdomain.PermInventoryManage},
		},
	}
	// Confirm requires human inventory_use or inventory_manage so revoked users cannot trigger HeadObject/mutations.
	confirmMembershipReq = uploadAccessReq
	// PresignDownload allows human inventory_read or integration_token inventory:read.
	downloadAccessReq = wsdomain.AccessRequirement{
		HumanPermission:  wsdomain.PermInventoryRead,
		IntegrationScope: wsdomain.ScopeInventoryRead,
	}
)

// AssetRepository manages media_assets persistence inside caller transactions or read queries.
type AssetRepository interface {
	InsertPending(ctx context.Context, q db.DBTX, asset domain.Asset) (domain.Asset, error)
	GetByID(ctx context.Context, q db.DBTX, workspaceID, mediaID uuid.UUID) (domain.Asset, error)
	GetByIDForUpdate(ctx context.Context, q db.DBTX, workspaceID, mediaID uuid.UUID) (domain.Asset, error)
	MarkReady(ctx context.Context, q db.DBTX, workspaceID, mediaID uuid.UUID, confirmedAt time.Time, byteSize int64, mimeType string) (domain.Asset, error)
	IsReady(ctx context.Context, q db.DBTX, workspaceID, mediaID uuid.UUID) (bool, error)
}

// AuditRecorder persists audit events inside the caller's database transaction.
type AuditRecorder interface {
	Record(ctx context.Context, q db.DBTX, ev auditrepo.Event) error
}

// WorkspaceAuthorizer verifies live workspace permissions inside a DBTX or pool.
type WorkspaceAuthorizer interface {
	AuthorizeTx(ctx context.Context, q db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

// PresignUploadInput holds parameters for POST /v1/media/presign-upload.
type PresignUploadInput struct {
	MediaID  *uuid.UUID
	Purpose  domain.Purpose
	MimeType string
	ByteSize int64
	SHA256   *string
}

// PresignUploadResult is returned by PresignUpload (201 Created).
type PresignUploadResult struct {
	MediaID         uuid.UUID         `json:"mediaId"`
	UploadURL       string            `json:"uploadUrl"`
	ExpiresAt       time.Time         `json:"expiresAt"`
	RequiredHeaders map[string]string `json:"requiredHeaders"`
}

// PresignDownloadResult is returned by PresignDownload (200 OK).
type PresignDownloadResult struct {
	MediaID     uuid.UUID `json:"mediaId"`
	DownloadURL string    `json:"downloadUrl"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// Config configures bucket and TTL settings for media presigned flows.
type Config struct {
	Bucket      string
	UploadTTL   time.Duration
	DownloadTTL time.Duration
}

// Service coordinates Garage S3 presigning, upload confirmation (HeadObject outside TX), and media validation.
type Service struct {
	pool       *pgxpool.Pool
	repo       AssetRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	store      storage.ObjectStore
	cfg        Config
	now        func() time.Time
}

// NewService constructs a media application Service. store may be nil when Garage is disabled in local dev.
func NewService(
	pool *pgxpool.Pool,
	repo AssetRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
	store storage.ObjectStore,
	cfg Config,
) *Service {
	if cfg.UploadTTL <= 0 {
		cfg.UploadTTL = 15 * time.Minute
	}
	if cfg.DownloadTTL <= 0 {
		cfg.DownloadTTL = 15 * time.Minute
	}
	return &Service{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		store:      store,
		cfg:        cfg,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

func (s *Service) ensureDeps(requireStorage bool) error {
	if s.pool == nil || s.repo == nil || s.audit == nil || s.authorizer == nil {
		return errors.New("media service is misconfigured: nil dependency")
	}
	if requireStorage && (s.store == nil || s.cfg.Bucket == "") {
		return domain.ErrStorageUnavailable
	}
	return nil
}

// PresignUpload registers a pending_upload media_assets row inside WithTx, commits it,
// and generates a Garage S3 presigned PUT URL strictly outside any open DB transaction.
func (s *Service) PresignUpload(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in PresignUploadInput,
) (PresignUploadResult, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return PresignUploadResult{}, wsdomain.ErrForbidden
	}
	if err := s.ensureDeps(true); err != nil {
		return PresignUploadResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return PresignUploadResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if err := domain.ValidateByteSize(in.ByteSize); err != nil {
		return PresignUploadResult{}, err
	}
	normMime, err := domain.NormalizeMimeType(in.MimeType)
	if err != nil {
		return PresignUploadResult{}, err
	}
	normSHA, err := domain.NormalizeOptionalSHA256(in.SHA256)
	if err != nil {
		return PresignUploadResult{}, err
	}

	var mediaID uuid.UUID
	if in.MediaID != nil {
		if !domain.IsValidUUIDv7(*in.MediaID) {
			return PresignUploadResult{}, fmt.Errorf("%w: mediaId must be a valid UUIDv7", domain.ErrValidation)
		}
		mediaID = *in.MediaID
	} else {
		mediaID, err = uuid.NewV7()
		if err != nil {
			return PresignUploadResult{}, fmt.Errorf("generate media id: %w", err)
		}
	}

	now := s.now().UTC()
	objectKey, err := domain.BuildObjectKey(workspaceID, mediaID, in.Purpose, normMime, now)
	if err != nil {
		return PresignUploadResult{}, err
	}

	var saved domain.Asset
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, uploadAccessReq); err != nil {
			return err
		}
		var err error
		saved, err = s.repo.InsertPending(ctx, tx, domain.Asset{
			ID:              mediaID,
			WorkspaceID:     workspaceID,
			Bucket:          s.cfg.Bucket,
			ObjectKey:       objectKey,
			Purpose:         in.Purpose,
			MimeType:        normMime,
			ByteSize:        in.ByteSize,
			SHA256:          normSHA,
			Status:          domain.StatusPendingUpload,
			CreatedByUserID: principal.UserID,
			CreatedAt:       now,
		})
		if err != nil {
			return err
		}
		entityID := saved.ID
		userID := principal.UserID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &userID,
			EventType:   "media.upload_presigned",
			EntityType:  "media_asset",
			EntityID:    &entityID,
			Metadata: map[string]any{
				"purpose":  string(saved.Purpose),
				"mimeType": saved.MimeType,
				"byteSize": saved.ByteSize,
			},
			OccurredAt: now,
		})
	})
	if err != nil {
		return PresignUploadResult{}, err
	}

	presigned, err := s.store.PresignPutObject(ctx, saved.Bucket, saved.ObjectKey, saved.MimeType, s.cfg.UploadTTL)
	if err != nil {
		return PresignUploadResult{}, fmt.Errorf("presign media upload: %w", err)
	}

	return PresignUploadResult{
		MediaID:         saved.ID,
		UploadURL:       presigned.URL,
		ExpiresAt:       presigned.ExpiresAt,
		RequiredHeaders: presigned.Headers,
	}, nil
}

// Confirm verifies the uploaded object in Garage via HeadObject outside any DB transaction,
// checks content length and MIME type, and transitions media_assets from pending_upload to ready.
func (s *Service) Confirm(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, mediaID uuid.UUID,
) (domain.Asset, error) {
	if principal.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(principal.UserID) {
		return domain.Asset{}, wsdomain.ErrForbidden
	}
	if err := s.ensureDeps(true); err != nil {
		return domain.Asset{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.Asset{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(mediaID) {
		return domain.Asset{}, fmt.Errorf("%w: mediaId must be a valid UUIDv7", domain.ErrValidation)
	}

	// Short read outside any long transaction so HeadObject never holds a DB TX or row lock.
	var asset domain.Asset
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, confirmMembershipReq)
		if err != nil {
			return err
		}
		loaded, err := s.repo.GetByID(ctx, tx, workspaceID, mediaID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("load media asset: %w", err)
		}
		if !canConfirmAsset(principal.UserID, wsCtx, loaded) {
			return wsdomain.ErrForbidden
		}
		asset = loaded
		return nil
	})
	if err != nil {
		return domain.Asset{}, err
	}

	if asset.Status == domain.StatusReady {
		return asset, nil
	}
	if asset.Status != domain.StatusPendingUpload {
		return domain.Asset{}, domain.ErrMediaNotConfirmed
	}

	// Perform Garage S3 HeadObject strictly outside any open PostgreSQL transaction.
	meta, err := s.store.HeadObject(ctx, asset.Bucket, asset.ObjectKey)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotFound) {
			return domain.Asset{}, domain.ErrMediaNotConfirmed
		}
		return domain.Asset{}, fmt.Errorf("verify uploaded object: %w", err)
	}
	if meta.ContentLength != asset.ByteSize {
		return domain.Asset{}, fmt.Errorf("%w: uploaded object size %d does not match declared byteSize %d", domain.ErrValidation, meta.ContentLength, asset.ByteSize)
	}
	actualMime, err := domain.NormalizeMimeType(meta.ContentType)
	if err != nil || actualMime != asset.MimeType {
		return domain.Asset{}, fmt.Errorf("%w: uploaded object Content-Type %q does not match declared mimeType %q", domain.ErrValidation, meta.ContentType, asset.MimeType)
	}

	now := s.now().UTC()
	var confirmed domain.Asset
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, confirmMembershipReq)
		if err != nil {
			return err
		}
		locked, err := s.repo.GetByIDForUpdate(ctx, tx, workspaceID, mediaID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("lock media asset: %w", err)
		}
		if !canConfirmAsset(principal.UserID, wsCtx, locked) {
			return wsdomain.ErrForbidden
		}
		if locked.Status == domain.StatusReady {
			confirmed = locked
			return nil
		}
		if locked.Status != domain.StatusPendingUpload {
			return domain.ErrMediaNotConfirmed
		}

		confirmed, err = s.repo.MarkReady(ctx, tx, workspaceID, mediaID, now, asset.ByteSize, asset.MimeType)
		if err != nil {
			return fmt.Errorf("mark media ready: %w", err)
		}
		entityID := confirmed.ID
		userID := principal.UserID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &userID,
			EventType:   "media.confirmed",
			EntityType:  "media_asset",
			EntityID:    &entityID,
			Metadata: map[string]any{
				"purpose":  string(confirmed.Purpose),
				"mimeType": confirmed.MimeType,
				"byteSize": confirmed.ByteSize,
			},
			OccurredAt: now,
		})
	})
	if err != nil {
		return domain.Asset{}, err
	}
	return confirmed, nil
}

// PresignDownload generates a short-TTL presigned GET URL for a confirmed (ready) media asset.
func (s *Service) PresignDownload(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, mediaID uuid.UUID,
) (PresignDownloadResult, error) {
	if err := s.ensureDeps(true); err != nil {
		return PresignDownloadResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return PresignDownloadResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(mediaID) {
		return PresignDownloadResult{}, fmt.Errorf("%w: mediaId must be a valid UUIDv7", domain.ErrValidation)
	}

	var asset domain.Asset
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, downloadAccessReq); err != nil {
			return err
		}
		loaded, err := s.repo.GetByID(ctx, tx, workspaceID, mediaID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("load media asset: %w", err)
		}
		asset = loaded
		return nil
	})
	if err != nil {
		return PresignDownloadResult{}, err
	}
	if asset.Status != domain.StatusReady {
		return PresignDownloadResult{}, domain.ErrMediaNotConfirmed
	}

	presigned, err := s.store.PresignGetObject(ctx, asset.Bucket, asset.ObjectKey, s.cfg.DownloadTTL)
	if err != nil {
		return PresignDownloadResult{}, fmt.Errorf("presign media download: %w", err)
	}

	return PresignDownloadResult{
		MediaID:     asset.ID,
		DownloadURL: presigned.URL,
		ExpiresAt:   presigned.ExpiresAt,
	}, nil
}

// EnsureReadyMediaTx verifies within the caller's DB transaction that mediaID exists in workspaceID
// with status = 'ready', returning domain.ErrMediaNotConfirmed otherwise.
func (s *Service) EnsureReadyMediaTx(
	ctx context.Context,
	tx db.DBTX,
	workspaceID, mediaID uuid.UUID,
) error {
	if s == nil || s.repo == nil {
		return errors.New("media service is misconfigured: nil repository")
	}
	if tx == nil {
		return errors.New("media validation transaction is nil")
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(mediaID) {
		return domain.ErrMediaNotConfirmed
	}
	ready, err := s.repo.IsReady(ctx, tx, workspaceID, mediaID)
	if err != nil {
		return fmt.Errorf("check media readiness: %w", err)
	}
	if !ready {
		return domain.ErrMediaNotConfirmed
	}
	return nil
}

func canConfirmAsset(userID uuid.UUID, wsCtx wsdomain.WorkspaceContext, asset domain.Asset) bool {
	if asset.CreatedByUserID == userID {
		return true
	}
	return wsCtx.HasPermission(wsdomain.PermInventoryUse) || wsCtx.HasPermission(wsdomain.PermInventoryManage)
}
