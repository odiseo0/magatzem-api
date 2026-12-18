package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/reader"
	"github.com/odiseo0/magatzem-api/internal/imports/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	mediaapp "github.com/odiseo0/magatzem-api/internal/media/application"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/storage"
	rfidapp "github.com/odiseo0/magatzem-api/internal/rfid/application"
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const excelContentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

var manageHumanReq = wsdomain.AccessRequirement{HumanPermission: wsdomain.PermInventoryManage}

// AuditRecorder persists audit events inside the caller's database transaction.
type AuditRecorder interface {
	Record(ctx context.Context, q db.DBTX, ev auditrepo.Event) error
}

// WorkspaceAuthorizer verifies live workspace membership permissions inside a DBTX.
type WorkspaceAuthorizer interface {
	AuthorizeTx(ctx context.Context, q db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, req wsdomain.AccessRequirement) (wsdomain.WorkspaceContext, error)
}

// MediaAssetStore encapsulates Garage S3 and media_assets operations via internal/media/application.
type MediaAssetStore interface {
	StorageAvailable() bool
	StoreServerAsset(ctx context.Context, workspaceID, actorUserID uuid.UUID, purpose mediadomain.Purpose, mimeType string, body []byte, eventType string) (mediadomain.Asset, error)
	GetReadyAssetObject(ctx context.Context, workspaceID, mediaID uuid.UUID, allowedPurposes []mediadomain.Purpose, maxBytes int64) (io.ReadCloser, mediadomain.Asset, error)
	PresignReadyAssetDownload(ctx context.Context, workspaceID, mediaID uuid.UUID, allowedPurposes []mediadomain.Purpose) (mediaapp.PresignDownloadResult, error)
}

// LocationWriter exposes transactional create/update operations on LocationService.
type LocationWriter interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.CreateLocationInput) (invdomain.Location, int64, error)
	UpdateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, locationID uuid.UUID, in invapp.UpdateLocationInput) (invdomain.Location, int64, error)
}

// SupplierWriter exposes transactional create/update operations on SupplierService.
type SupplierWriter interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.CreateSupplierInput) (invdomain.Supplier, int64, error)
	UpdateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, supplierID uuid.UUID, in invapp.UpdateSupplierInput) (invdomain.Supplier, int64, error)
}

// ItemWriter exposes transactional create/update/uom operations on ItemService.
type ItemWriter interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.CreateItemInput) (invdomain.ItemWithUOMs, int64, error)
	UpdateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, itemID uuid.UUID, in invapp.UpdateItemInput) (invdomain.ItemWithUOMs, int64, error)
	UpsertItemUOMTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, itemID uuid.UUID, in invapp.UpsertItemUOMInput) (invdomain.ItemUOM, int64, error)
}

// MovementWriter exposes transactional Kardex movement creation on MovementService.
type MovementWriter interface {
	RecordTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.RecordMovementInput, manageReceipt bool) (invdomain.RecordMovementResult, int64, error)
}

// RFIDTagWriter exposes transactional create/update operations on rfid/application.Service.
type RFIDTagWriter interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in rfidapp.CreateTagInput) (rfiddomain.RFIDTag, int64, error)
	UpdateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, tagID uuid.UUID, in rfidapp.UpdateTagInput) (rfiddomain.RFIDTag, int64, error)
}

// CreateJobInput holds parameters for POST /v1/imports.
type CreateJobInput struct {
	EntityKind        domain.EntityKind
	SourceMediaID     uuid.UUID
	FileFormat        domain.FileFormat
	SheetName         *string
	HeaderRow         int
	Delimiter         *string
	MappingTemplateID *uuid.UUID
	Mapping           map[string]string
}

// ValidateJobInput holds parameters for POST /v1/imports/{jobId}/validate.
type ValidateJobInput struct {
	SheetName     *string
	HeaderRow     *int
	Delimiter     *string
	ImportMode    *domain.ImportMode
	CommitPolicy  *domain.CommitPolicy
	DateFormat    *domain.DateFormat
	DecimalFormat *domain.DecimalFormat
	Mapping       map[string]string
}

// CreateMappingTemplateInput holds parameters for POST /v1/imports/mapping-templates.
type CreateMappingTemplateInput struct {
	EntityKind domain.EntityKind
	Name       string
	Mapping    map[string]string
	Options    map[string]any
}

// JobDetail bundles an import_jobs record with its sample error rows (up to 100) for inspection.
type JobDetail struct {
	Job       repository.ImportJob    `json:"job"`
	ErrorRows []repository.ImportJobRow `json:"errorRows,omitempty"`
}

// previewPayload extends reader.PreviewResult with suggested column mappings.
type previewPayload struct {
	VisibleSheets    []string          `json:"visibleSheets"`
	SelectedSheet    string            `json:"selectedSheet,omitempty"`
	HeaderRow        int               `json:"headerRow"`
	EncodingUsed     string            `json:"encodingUsed"`
	DelimiterUsed    string            `json:"delimiterUsed,omitempty"`
	Date1904         bool              `json:"date1904"`
	Headers          []string          `json:"headers"`
	SampleRows       [][]string        `json:"sampleRows"`
	SuggestedMapping map[string]string `json:"suggestedMapping"`
}

// Normalized per-entity staging structures written by ValidateJob and consumed by CommitJob.

type normalizedLocation struct {
	ExistingID   *uuid.UUID      `json:"existingId,omitempty"`
	Code         string          `json:"code"`
	Name         *string         `json:"name,omitempty"`
	LocationType *string         `json:"locationType,omitempty"`
	LocationRole *string         `json:"locationRole,omitempty"`
	ParentID     *uuid.UUID      `json:"parentId,omitempty"`
	ParentCode   *string         `json:"parentCode,omitempty"`
	Depth        int             `json:"depth"`
	QRToken      *string         `json:"qrToken,omitempty"`
	RFIDEPC      *string         `json:"rfidEpc,omitempty"`
	MapX         *string         `json:"mapX,omitempty"`
	MapY         *string         `json:"mapY,omitempty"`
	Status       *string         `json:"status,omitempty"`
	Mapped       map[string]bool `json:"mapped"`
}

type normalizedSupplier struct {
	ExistingID      *uuid.UUID      `json:"existingId,omitempty"`
	Name            string          `json:"name"`
	PhoneCode       *string         `json:"phoneCode,omitempty"`
	Phone           *string         `json:"phone,omitempty"`
	Email           *string         `json:"email,omitempty"`
	AvgLeadTimeDays *int            `json:"avgLeadTimeDays,omitempty"`
	Notes           *string         `json:"notes,omitempty"`
	Status          *string         `json:"status,omitempty"`
	Mapped          map[string]bool `json:"mapped"`
}

type normalizedItem struct {
	ExistingID          *uuid.UUID      `json:"existingId,omitempty"`
	SKU                 *string         `json:"sku,omitempty"`
	Barcode             *string         `json:"barcode,omitempty"`
	QRToken             *string         `json:"qrToken,omitempty"`
	Name                *string         `json:"name,omitempty"`
	ItemKind            *string         `json:"itemKind,omitempty"`
	Category            *string         `json:"category,omitempty"`
	BaseUnit            *string         `json:"baseUnit,omitempty"`
	PackSizeNote        *string         `json:"packSizeNote,omitempty"`
	MinStock            *int            `json:"minStock,omitempty"`
	ParLevel            *int            `json:"parLevel,omitempty"`
	SafetyStockDays     *int            `json:"safetyStockDays,omitempty"`
	OrderingCost        *string         `json:"orderingCost,omitempty"`
	HoldingCostAnnual   *string         `json:"holdingCostAnnual,omitempty"`
	LastUnitCost        *string         `json:"lastUnitCost,omitempty"`
	LastSalePrice       *string         `json:"lastSalePrice,omitempty"`
	Currency            *string         `json:"currency,omitempty"`
	PreferredSupplierID *uuid.UUID      `json:"preferredSupplierId,omitempty"`
	DefaultLocationID   *uuid.UUID      `json:"defaultLocationId,omitempty"`
	AssetStatus         *string         `json:"assetStatus,omitempty"`
	MaintenanceNotes    *string         `json:"maintenanceNotes,omitempty"`
	NextMaintenanceDate *string         `json:"nextMaintenanceDate,omitempty"`
	Notes               *string         `json:"notes,omitempty"`
	Status              *string         `json:"status,omitempty"`
	CustomAttributes    map[string]any  `json:"customAttributes,omitempty"`
	Mapped              map[string]bool `json:"mapped"`
}

type normalizedItemUOM struct {
	ExistingID   *uuid.UUID      `json:"existingId,omitempty"`
	ItemID       uuid.UUID       `json:"itemId"`
	UOMCode      string          `json:"uomCode"`
	UOMLabel     string          `json:"uomLabel"`
	FactorToBase int             `json:"factorToBase"`
	Barcode      *string         `json:"barcode,omitempty"`
	UsageRole    string          `json:"usageRole"`
	Mapped       map[string]bool `json:"mapped"`
}

type normalizedRFIDTag struct {
	ExistingID *uuid.UUID      `json:"existingId,omitempty"`
	EPC        string          `json:"epc"`
	TID        *string         `json:"tid,omitempty"`
	TagType    *string         `json:"tagType,omitempty"`
	TargetType *string         `json:"targetType,omitempty"`
	ItemID     *uuid.UUID      `json:"itemId,omitempty"`
	ItemUOMID  *uuid.UUID      `json:"itemUomId,omitempty"`
	BatchID    *uuid.UUID      `json:"batchId,omitempty"`
	LocationID *uuid.UUID      `json:"locationId,omitempty"`
	Status     *string         `json:"status,omitempty"`
	Mapped     map[string]bool `json:"mapped"`
}

type normalizedInitialStock struct {
	ItemID     uuid.UUID `json:"itemId"`
	LocationID uuid.UUID `json:"locationId"`
	Qty        int       `json:"qty"`
	BatchCode  *string   `json:"batchCode,omitempty"`
	ExpiresAt  *string   `json:"expiresAt,omitempty"`
	UnitCost   *string   `json:"unitCost,omitempty"`
	Currency   *string   `json:"currency,omitempty"`
	Notes      *string   `json:"notes,omitempty"`
}

// Service coordinates bulk Excel/CSV import preview, dry-run validation, mapping templates,
// and idempotent transactional commit execution.
type Service struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	mediaStore MediaAssetStore
	locSvc     LocationWriter
	supSvc     SupplierWriter
	itemSvc    ItemWriter
	movSvc     MovementWriter
	rfidSvc    RFIDTagWriter
	now        func() time.Time
	wakeCh     chan struct{}
	workerWg   sync.WaitGroup
}

// NewService constructs an imports application Service.
// mediaStore may be nil when Garage S3 is disabled in local development.
func NewService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
	mediaStore MediaAssetStore,
	locSvc LocationWriter,
	supSvc SupplierWriter,
	itemSvc ItemWriter,
	movSvc MovementWriter,
	rfidSvc RFIDTagWriter,
) *Service {
	return &Service{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		mediaStore: mediaStore,
		locSvc:     locSvc,
		supSvc:     supSvc,
		itemSvc:    itemSvc,
		movSvc:     movSvc,
		rfidSvc:    rfidSvc,
		now:        func() time.Time { return time.Now().UTC() },
		wakeCh:     make(chan struct{}, 16),
	}
}

// WithClock overrides the clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

func (s *Service) ensureCoreDeps() error {
	if s.pool == nil || s.repo == nil || s.audit == nil || s.authorizer == nil {
		return errors.New("imports service is misconfigured: nil dependency")
	}
	return nil
}

func (s *Service) ensureCommitDeps() error {
	if err := s.ensureCoreDeps(); err != nil {
		return err
	}
	if s.locSvc == nil || s.supSvc == nil || s.itemSvc == nil || s.movSvc == nil || s.rfidSvc == nil {
		return errors.New("imports service is misconfigured: nil writer dependency")
	}
	return nil
}

func ensureHumanCaller(p authdomain.Principal) error {
	if p.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(p.UserID) {
		return wsdomain.ErrForbidden
	}
	return nil
}

func (s *Service) authorizeManage(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID) error {
	return db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		_, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq)
		return err
	})
}

func (s *Service) ensureMediaStorage() error {
	if s.mediaStore == nil || !s.mediaStore.StorageAvailable() {
		return domain.ErrStorageUnavailable
	}
	return nil
}

func (s *Service) downloadImportSource(ctx context.Context, workspaceID, mediaID uuid.UUID) ([]byte, error) {
	rc, _, err := s.mediaStore.GetReadyAssetObject(
		ctx, workspaceID, mediaID,
		[]mediadomain.Purpose{mediadomain.PurposeImportFile},
		domain.MaxFileBytes,
	)
	if err != nil {
		switch {
		case errors.Is(err, mediadomain.ErrNotFound):
			return nil, domain.ErrNotFound
		case errors.Is(err, mediadomain.ErrMediaNotConfirmed):
			return nil, err
		case errors.Is(err, storage.ErrObjectTooLarge):
			return nil, fmt.Errorf("%w: import file exceeds 25 MiB limit", domain.ErrValidation)
		case errors.Is(err, mediadomain.ErrStorageUnavailable):
			return nil, domain.ErrStorageUnavailable
		default:
			return nil, err
		}
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		if errors.Is(err, storage.ErrObjectTooLarge) {
			return nil, fmt.Errorf("%w: import file exceeds 25 MiB limit", domain.ErrValidation)
		}
		return nil, fmt.Errorf("read import source object: %w", err)
	}
	return data, nil
}

// CreateJob validates an uploaded import_file in Garage, previews headers/encoding/delimiter/sheets,
// resolves optional mapping templates or auto-suggestions, and persists the staging import_jobs record.
func (s *Service) CreateJob(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateJobInput,
) (repository.ImportJob, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return repository.ImportJob{}, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return repository.ImportJob{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(in.SourceMediaID) {
		return repository.ImportJob{}, fmt.Errorf("%w: workspaceId and sourceMediaId must be valid UUIDv7", domain.ErrValidation)
	}
	if !in.EntityKind.Valid() {
		return repository.ImportJob{}, fmt.Errorf("%w: unsupported entityKind %q", domain.ErrValidation, in.EntityKind)
	}
	if !in.FileFormat.Valid() {
		return repository.ImportJob{}, fmt.Errorf("%w: unsupported fileFormat %q", domain.ErrValidation, in.FileFormat)
	}
	if in.HeaderRow < 0 || in.HeaderRow > 20 {
		return repository.ImportJob{}, fmt.Errorf("%w: headerRow must be between 1 and 20", domain.ErrValidation)
	}
	if in.Delimiter != nil && *in.Delimiter != "," && *in.Delimiter != ";" && *in.Delimiter != "\t" {
		return repository.ImportJob{}, fmt.Errorf("%w: delimiter must be ',', ';', or '\\t'", domain.ErrValidation)
	}
	if in.MappingTemplateID != nil && !domain.IsValidUUIDv7(*in.MappingTemplateID) {
		return repository.ImportJob{}, fmt.Errorf("%w: mappingTemplateId must be a valid UUIDv7", domain.ErrValidation)
	}

	// Enforce live human inventory_manage permission and optional template lookup BEFORE checking 503 storage.
	var tpl *repository.MappingTemplate
	if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		if in.MappingTemplateID != nil {
			list, err := s.repo.ListMappingTemplates(ctx, tx, workspaceID, &in.EntityKind)
			if err != nil {
				return err
			}
			for i := range list {
				if list[i].ID == *in.MappingTemplateID {
					matched := list[i]
					tpl = &matched
					break
				}
			}
			if tpl == nil {
				return domain.ErrNotFound
			}
		}
		return nil
	}); err != nil {
		return repository.ImportJob{}, err
	}

	if err := s.ensureMediaStorage(); err != nil {
		return repository.ImportJob{}, err
	}

	rawBytes, err := s.downloadImportSource(ctx, workspaceID, in.SourceMediaID)
	if err != nil {
		return repository.ImportJob{}, err
	}

	var sheetName string
	if in.SheetName != nil {
		sheetName = strings.TrimSpace(*in.SheetName)
	}
	var delim string
	if in.Delimiter != nil {
		delim = *in.Delimiter
	}
	preview, err := reader.Preview(in.FileFormat, rawBytes, reader.ParseOptions{
		SheetName: sheetName,
		HeaderRow: in.HeaderRow,
		Delimiter: delim,
	})
	if err != nil {
		return repository.ImportJob{}, err
	}

	suggested := domain.SuggestMapping(in.EntityKind, preview.Headers)
	resolvedMapping := suggested
	if tpl != nil {
		var tplMap map[string]string
		if err := json.Unmarshal(tpl.MappingJSON, &tplMap); err == nil && len(tplMap) > 0 {
			resolvedMapping = tplMap
		}
	}
	if len(in.Mapping) > 0 {
		resolvedMapping = in.Mapping
	}
	if err := validateMappingMap(in.EntityKind, resolvedMapping); err != nil {
		return repository.ImportJob{}, err
	}

	mappingBytes, err := json.Marshal(resolvedMapping)
	if err != nil {
		return repository.ImportJob{}, fmt.Errorf("marshal mapping: %w", err)
	}
	previewBytes, err := json.Marshal(previewPayload{
		VisibleSheets:    preview.VisibleSheets,
		SelectedSheet:    preview.SelectedSheet,
		HeaderRow:        preview.HeaderRow,
		EncodingUsed:     preview.EncodingUsed,
		DelimiterUsed:    preview.DelimiterUsed,
		Date1904:         preview.Date1904,
		Headers:          preview.Headers,
		SampleRows:       preview.SampleRows,
		SuggestedMapping: suggested,
	})
	if err != nil {
		return repository.ImportJob{}, fmt.Errorf("marshal preview: %w", err)
	}
	warningsSlice := preview.Warnings
	if warningsSlice == nil {
		warningsSlice = []string{}
	}
	warningsBytes, err := json.Marshal(warningsSlice)
	if err != nil {
		return repository.ImportJob{}, fmt.Errorf("marshal warnings: %w", err)
	}

	var selSheetPtr *string
	if preview.SelectedSheet != "" {
		sVal := preview.SelectedSheet
		selSheetPtr = &sVal
	}
	var selDelimPtr *string
	if preview.DelimiterUsed != "" {
		dVal := preview.DelimiterUsed
		selDelimPtr = &dVal
	}

	now := s.now().UTC()
	jobID, err := uuid.NewV7()
	if err != nil {
		return repository.ImportJob{}, fmt.Errorf("generate import job id: %w", err)
	}

	var created repository.ImportJob
	if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		inserted, err := s.repo.InsertJob(ctx, tx, repository.ImportJob{
			ID:              jobID,
			WorkspaceID:     workspaceID,
			EntityKind:      in.EntityKind,
			SourceMediaID:   in.SourceMediaID,
			FileFormat:      in.FileFormat,
			SheetName:       selSheetPtr,
			HeaderRow:       preview.HeaderRow,
			EncodingUsed:    preview.EncodingUsed,
			DelimiterUsed:   selDelimPtr,
			ImportMode:      domain.ImportModeCreateOnly,
			CommitPolicy:    domain.PolicyAllOrNothing,
			DateFormat:      domain.DateFormatISO,
			DecimalFormat:   domain.DecimalDot,
			MappingJSON:     mappingBytes,
			PreviewJSON:     previewBytes,
			WarningsJSON:    warningsBytes,
			Status:          domain.JobStatusPreviewed,
			CreatedByUserID: principal.UserID,
			CreatedAt:       now,
		})
		if err != nil {
			return err
		}
		created = inserted

		entID := created.ID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &principal.UserID,
			EventType:   "import_job.created",
			EntityType:  "import_job",
			EntityID:    &entID,
			Metadata: map[string]any{
				"entityKind":    string(created.EntityKind),
				"fileFormat":    string(created.FileFormat),
				"encodingUsed":  created.EncodingUsed,
				"headerRow":     created.HeaderRow,
				"sourceMediaId": created.SourceMediaID.String(),
			},
			OccurredAt: now,
		})
	}); err != nil {
		return repository.ImportJob{}, err
	}
	return created, nil
}

// GetJob returns an import job and up to 100 staged error rows (human inventory_manage).
func (s *Service) GetJob(ctx context.Context, principal authdomain.Principal, workspaceID, jobID uuid.UUID) (JobDetail, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return JobDetail{}, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return JobDetail{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(jobID) {
		return JobDetail{}, fmt.Errorf("%w: workspaceId and jobId must be valid UUIDv7", domain.ErrValidation)
	}

	var detail JobDetail
	if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		job, err := s.repo.GetJobByID(ctx, tx, workspaceID, jobID)
		if err != nil {
			return err
		}
		errRows, err := s.repo.ListJobRowsByStatus(ctx, tx, workspaceID, jobID, []domain.RowStatus{domain.RowStatusError})
		if err != nil {
			return err
		}
		if len(errRows) > 100 {
			errRows = errRows[:100]
		}
		detail = JobDetail{
			Job:       job,
			ErrorRows: errRows,
		}
		return nil
	}); err != nil {
		return JobDetail{}, err
	}
	return detail, nil
}

// PresignErrorReport generates a short-lived presigned Garage URL for a job's error_report.xlsx (human inventory_manage).
func (s *Service) PresignErrorReport(ctx context.Context, principal authdomain.Principal, workspaceID, jobID uuid.UUID) (mediaapp.PresignDownloadResult, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return mediaapp.PresignDownloadResult{}, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return mediaapp.PresignDownloadResult{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(jobID) {
		return mediaapp.PresignDownloadResult{}, fmt.Errorf("%w: workspaceId and jobId must be valid UUIDv7", domain.ErrValidation)
	}

	var job repository.ImportJob
	if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		var err error
		job, err = s.repo.GetJobByID(ctx, tx, workspaceID, jobID)
		return err
	}); err != nil {
		return mediaapp.PresignDownloadResult{}, err
	}

	if job.ErrorReportMediaID == nil {
		return mediaapp.PresignDownloadResult{}, domain.ErrNotFound
	}
	if err := s.ensureMediaStorage(); err != nil {
		return mediaapp.PresignDownloadResult{}, err
	}
	res, err := s.mediaStore.PresignReadyAssetDownload(ctx, workspaceID, *job.ErrorReportMediaID, []mediadomain.Purpose{mediadomain.PurposeExportReport})
	if err != nil {
		if errors.Is(err, mediadomain.ErrStorageUnavailable) {
			return mediaapp.PresignDownloadResult{}, domain.ErrStorageUnavailable
		}
		return mediaapp.PresignDownloadResult{}, err
	}
	return res, nil
}

// ListMappingTemplates lists saved mapping templates in workspaceID (human inventory_manage).
func (s *Service) ListMappingTemplates(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID, entityKind *domain.EntityKind) ([]repository.MappingTemplate, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return nil, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if entityKind != nil && !entityKind.Valid() {
		return nil, fmt.Errorf("%w: unsupported entityKind %q", domain.ErrValidation, *entityKind)
	}

	var out []repository.MappingTemplate
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		var err error
		out, err = s.repo.ListMappingTemplates(ctx, tx, workspaceID, entityKind)
		return err
	})
	return out, err
}

// CreateMappingTemplate saves a reusable mapping template (human inventory_manage).
func (s *Service) CreateMappingTemplate(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID, in CreateMappingTemplateInput) (repository.MappingTemplate, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return repository.MappingTemplate{}, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return repository.MappingTemplate{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return repository.MappingTemplate{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !in.EntityKind.Valid() {
		return repository.MappingTemplate{}, fmt.Errorf("%w: unsupported entityKind %q", domain.ErrValidation, in.EntityKind)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 120 {
		return repository.MappingTemplate{}, fmt.Errorf("%w: name must be between 1 and 120 characters", domain.ErrValidation)
	}
	if len(in.Mapping) == 0 {
		return repository.MappingTemplate{}, fmt.Errorf("%w: mapping cannot be empty", domain.ErrValidation)
	}
	if err := validateMappingMap(in.EntityKind, in.Mapping); err != nil {
		return repository.MappingTemplate{}, err
	}
	mapJSON, err := json.Marshal(in.Mapping)
	if err != nil {
		return repository.MappingTemplate{}, fmt.Errorf("marshal mapping: %w", err)
	}
	optJSON := json.RawMessage(`{}`)
	if in.Options != nil {
		optJSON, err = json.Marshal(in.Options)
		if err != nil {
			return repository.MappingTemplate{}, fmt.Errorf("marshal options: %w", err)
		}
	}

	tplID, err := uuid.NewV7()
	if err != nil {
		return repository.MappingTemplate{}, fmt.Errorf("generate template id: %w", err)
	}
	now := s.now().UTC()
	var saved repository.MappingTemplate
	if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		var err error
		saved, err = s.repo.InsertMappingTemplate(ctx, tx, repository.MappingTemplate{
			ID:              tplID,
			WorkspaceID:     workspaceID,
			EntityKind:      in.EntityKind,
			Name:            name,
			MappingJSON:     mapJSON,
			OptionsJSON:     optJSON,
			CreatedByUserID: principal.UserID,
			CreatedAt:       now,
		})
		if err != nil {
			return err
		}
		entID := saved.ID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &principal.UserID,
			EventType:   "import_mapping_template.created",
			EntityType:  "import_mapping_template",
			EntityID:    &entID,
			Metadata:    map[string]any{"entityKind": string(saved.EntityKind), "name": saved.Name},
			OccurredAt:  now,
		})
	}); err != nil {
		return repository.MappingTemplate{}, err
	}
	return saved, nil
}

// DeleteMappingTemplate removes a mapping template from workspaceID (human inventory_manage).
func (s *Service) DeleteMappingTemplate(ctx context.Context, principal authdomain.Principal, workspaceID, templateID uuid.UUID) error {
	if err := ensureHumanCaller(principal); err != nil {
		return err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(templateID) {
		return fmt.Errorf("%w: workspaceId and templateId must be valid UUIDv7", domain.ErrValidation)
	}
	now := s.now().UTC()
	return db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		if err := s.repo.DeleteMappingTemplate(ctx, tx, workspaceID, templateID); err != nil {
			return err
		}
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &principal.UserID,
			EventType:   "import_mapping_template.deleted",
			EntityType:  "import_mapping_template",
			EntityID:    &templateID,
			OccurredAt:  now,
		})
	})
}

func validateMappingMap(entity domain.EntityKind, m map[string]string) error {
	usedTargets := make(map[string]string, len(m))
	for src, tgt := range m {
		s := strings.TrimSpace(src)
		t := strings.TrimSpace(tgt)
		if s == "" || t == "" {
			return fmt.Errorf("%w: mapping keys and targets must be non-empty", domain.ErrValidation)
		}
		if !domain.IsAllowedMappingTarget(entity, t) {
			return fmt.Errorf("%w: unsupported target field %q for %s", domain.ErrValidation, t, entity)
		}
		if prevSrc, dup := usedTargets[t]; dup && prevSrc != s {
			return fmt.Errorf("%w: duplicate target field %q mapped from %q and %q", domain.ErrValidation, t, prevSrc, s)
		}
		usedTargets[t] = s
	}
	return nil
}

func (s *Service) signalWorker() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}
