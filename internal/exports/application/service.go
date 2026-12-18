package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	analyticsdomain "github.com/odiseo0/magatzem-api/internal/analytics/domain"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	"github.com/odiseo0/magatzem-api/internal/exports/excel"
	exportpdf "github.com/odiseo0/magatzem-api/internal/exports/pdf"
	"github.com/odiseo0/magatzem-api/internal/exports/repository"
	mediaapp "github.com/odiseo0/magatzem-api/internal/media/application"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	platformpdf "github.com/odiseo0/magatzem-api/internal/platform/pdf"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

var (
	manageHumanReq    = wsdomain.AccessRequirement{HumanPermission: wsdomain.PermInventoryManage}
	readHumanReq      = wsdomain.AccessRequirement{HumanPermission: wsdomain.PermInventoryRead}
	analyticsHumanReq = wsdomain.AccessRequirement{HumanPermission: wsdomain.PermAnalyticsRead}
	anyExportReadReq  = wsdomain.AccessRequirement{
		AnyOf: []wsdomain.AccessRequirement{readHumanReq, analyticsHumanReq},
	}
)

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

// AnalyticsReader provides single-source-of-truth ABC, ROP/EOQ, and KPI computations.
type AnalyticsReader interface {
	WeeklyKPIs(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID) (analyticsdomain.WeeklyKPIs, error)
	ABC(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID, windowDays int) (analyticsdomain.ABCClassificationResult, error)
	ReplenishmentRecommendations(ctx context.Context, principal authdomain.Principal, workspaceID uuid.UUID) ([]analyticsdomain.ReplenishmentRecommendation, error)
}

// CreateExportParams holds optional report filter parameters stored in export_jobs.params_json.
type CreateExportParams struct {
	Delimiter  domain.CSVDelimiter `json:"delimiter,omitempty"`
	WindowDays int                 `json:"windowDays,omitempty"`
	From       *time.Time          `json:"from,omitempty"`
	To         *time.Time          `json:"to,omitempty"`
}

// CreateExportInput holds parameters for POST /v1/exports.
type CreateExportInput struct {
	ReportKind domain.ReportKind
	Format     domain.ExportFormat
	Params     CreateExportParams
}

// RenderLabelsInput holds parameters for POST /v1/exports/labels/pdf.
type RenderLabelsInput struct {
	Preset      domain.LabelPreset
	ItemIDs     []uuid.UUID
	LocationIDs []uuid.UUID
}

// Service coordinates Excel/CSV exports, smart import templates, Gotenberg PDFs, and async export jobs.
type Service struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	mediaStore MediaAssetStore
	analytics  AnalyticsReader
	pdfClient  platformpdf.PDFRenderer
	pdfTpl     *exportpdf.Renderer
	now        func() time.Time
	wakeCh     chan struct{}
	workerWg   sync.WaitGroup
}

// NewService constructs an exports application Service.
// mediaStore and pdfClient may be nil when Garage or Gotenberg are disabled in local dev.
func NewService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
	mediaStore MediaAssetStore,
	analytics AnalyticsReader,
	pdfClient platformpdf.PDFRenderer,
) (*Service, error) {
	tpl, err := exportpdf.NewRenderer()
	if err != nil {
		return nil, err
	}
	return &Service{
		pool:       pool,
		repo:       repo,
		audit:      audit,
		authorizer: authorizer,
		mediaStore: mediaStore,
		analytics:  analytics,
		pdfClient:  pdfClient,
		pdfTpl:     tpl,
		now:        func() time.Time { return time.Now().UTC() },
		wakeCh:     make(chan struct{}, 16),
	}, nil
}

// WithClock overrides the clock (intended for deterministic tests).
func (s *Service) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

func (s *Service) ensureCoreDeps() error {
	if s.pool == nil || s.repo == nil || s.audit == nil || s.authorizer == nil || s.pdfTpl == nil {
		return errors.New("exports service is misconfigured: nil dependency")
	}
	return nil
}

func ensureHumanCaller(p authdomain.Principal) error {
	if p.Kind != authdomain.PrincipalUser || !domain.IsValidUUIDv7(p.UserID) {
		return wsdomain.ErrForbidden
	}
	return nil
}

// DownloadImportTemplate generates a smart .xlsx import template for entity (requires human inventory_manage).
func (s *Service) DownloadImportTemplate(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	entity domain.TemplateEntity,
) ([]byte, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return nil, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !entity.Valid() {
		return nil, fmt.Errorf("%w: unsupported template entity %q", domain.ErrValidation, entity)
	}

	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		_, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq)
		return err
	})
	if err != nil {
		return nil, err
	}
	return excel.GenerateImportTemplate(entity)
}

// RenderRestockOrderPDF renders a formal Restock Order PDF synchronously via Gotenberg v8.
func (s *Service) RenderRestockOrderPDF(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, orderID uuid.UUID,
) ([]byte, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return nil, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(orderID) {
		return nil, fmt.Errorf("%w: workspaceId and orderId must be valid UUIDv7", domain.ErrValidation)
	}

	var (
		wsName string
		rec    repository.RestockOrderRecord
	)
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readHumanReq)
		if err != nil {
			return err
		}
		if s.pdfClient == nil {
			return domain.ErrPDFUnavailable
		}
		wsName = wsCtx.Name
		loaded, err := s.repo.GetRestockOrderForPDF(ctx, tx, workspaceID, orderID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("load restock order for pdf: %w", err)
		}
		rec = loaded
		return nil
	})
	if err != nil {
		return nil, err
	}

	doc := buildRestockOrderDoc(wsName, rec, s.now().UTC())
	req, err := s.pdfTpl.BuildRestockOrder(doc, true)
	if err != nil {
		return nil, err
	}
	return s.pdfClient.RenderHTML(ctx, req)
}

// RenderCycleCountPDF renders a Cycle Count PDF synchronously via Gotenberg v8.
func (s *Service) RenderCycleCountPDF(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, cycleCountID uuid.UUID,
) ([]byte, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return nil, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(cycleCountID) {
		return nil, fmt.Errorf("%w: workspaceId and cycleCountId must be valid UUIDv7", domain.ErrValidation)
	}

	var (
		wsName string
		rec    repository.CycleCountRecord
	)
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readHumanReq)
		if err != nil {
			return err
		}
		if s.pdfClient == nil {
			return domain.ErrPDFUnavailable
		}
		wsName = wsCtx.Name
		loaded, err := s.repo.GetCycleCountForPDF(ctx, tx, workspaceID, cycleCountID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("load cycle count for pdf: %w", err)
		}
		rec = loaded
		return nil
	})
	if err != nil {
		return nil, err
	}

	completedAt := "En progreso"
	if rec.CompletedAt != nil {
		completedAt = rec.CompletedAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	lines := make([]exportpdf.CycleCountLineDoc, 0, len(rec.Lines))
	for _, l := range rec.Lines {
		lines = append(lines, exportpdf.CycleCountLineDoc{
			SKU:          l.SKU,
			ItemName:     l.ItemName,
			LocationCode: l.LocationCode,
			SystemQty:    l.SystemQty,
			CountedQty:   l.CountedQty,
			Delta:        l.Delta,
			Resolution:   l.Resolution,
		})
	}
	req, err := s.pdfTpl.BuildCycleCount(exportpdf.CycleCountDoc{
		Meta: exportpdf.HeaderFooterMeta{
			WorkspaceName: wsName,
			GeneratedAt:   s.now().UTC().Format("2006-01-02 15:04 UTC"),
		},
		CycleCountID: rec.CycleCountID.String(),
		Status:       rec.Status,
		ABCScope:     rec.ABCScope,
		LocationName: rec.LocationName,
		CompletedAt:  completedAt,
		Lines:        lines,
	}, true)
	if err != nil {
		return nil, err
	}
	return s.pdfClient.RenderHTML(ctx, req)
}

// RenderWeeklyKPIsPDF renders the Monday Executive KPIs + ABC + ROP/EOQ PDF synchronously (requires analytics_read).
func (s *Service) RenderWeeklyKPIsPDF(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
) ([]byte, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return nil, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return nil, err
	}
	if s.analytics == nil {
		return nil, errors.New("analytics reader is not configured")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}

	var wsName string
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, analyticsHumanReq)
		if err != nil {
			return err
		}
		if s.pdfClient == nil {
			return domain.ErrPDFUnavailable
		}
		wsName = wsCtx.Name
		return nil
	})
	if err != nil {
		return nil, err
	}

	doc, err := s.buildWeeklyKPIsDoc(ctx, principal, workspaceID, wsName)
	if err != nil {
		return nil, err
	}
	req, err := s.pdfTpl.BuildWeeklyKPIs(doc, true)
	if err != nil {
		return nil, err
	}
	return s.pdfClient.RenderHTML(ctx, req)
}

// RenderLabelsPDF renders A4/Letter or thermal QR/Code128 label sheets synchronously via Gotenberg v8.
func (s *Service) RenderLabelsPDF(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in RenderLabelsInput,
) ([]byte, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return nil, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return nil, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return nil, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if in.Preset == "" {
		in.Preset = domain.LabelPresetA4Grid
	}
	if !in.Preset.Valid() {
		return nil, fmt.Errorf("%w: unsupported label preset %q", domain.ErrValidation, in.Preset)
	}
	totalReq := len(in.ItemIDs) + len(in.LocationIDs)
	if totalReq == 0 || totalReq > domain.MaxLabelItems {
		return nil, fmt.Errorf("%w: total itemIds + locationIds must be between 1 and %d", domain.ErrValidation, domain.MaxLabelItems)
	}
	for _, id := range in.ItemIDs {
		if !domain.IsValidUUIDv7(id) {
			return nil, fmt.Errorf("%w: itemIds must contain valid UUIDv7 values", domain.ErrValidation)
		}
	}
	for _, id := range in.LocationIDs {
		if !domain.IsValidUUIDv7(id) {
			return nil, fmt.Errorf("%w: locationIds must contain valid UUIDv7 values", domain.ErrValidation)
		}
	}

	var targets []repository.LabelTargetRecord
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, readHumanReq); err != nil {
			return err
		}
		if s.pdfClient == nil {
			return domain.ErrPDFUnavailable
		}
		loaded, err := s.repo.ListLabelTargets(ctx, tx, workspaceID, in.ItemIDs, in.LocationIDs)
		if err != nil {
			return err
		}
		targets = loaded
		return nil
	})
	if err != nil {
		return nil, err
	}

	specs := make([]exportpdf.LabelSpec, 0, len(targets))
	for _, tgt := range targets {
		specs = append(specs, exportpdf.LabelSpec{
			Title:        tgt.Title,
			Subtitle:     tgt.Subtitle,
			CodeText:     tgt.CodeText,
			QRPayload:    tgt.QRPayload,
			BarcodeValue: tgt.BarcodeValue,
		})
	}
	req, err := s.pdfTpl.BuildLabels(in.Preset, specs, true)
	if err != nil {
		return nil, err
	}
	return s.pdfClient.RenderHTML(ctx, req)
}

// CreateExportJob enqueues an asynchronous Excel/CSV/PDF export backed by Garage S3 (202 Accepted).
func (s *Service) CreateExportJob(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in CreateExportInput,
) (repository.ExportJob, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return repository.ExportJob{}, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return repository.ExportJob{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return repository.ExportJob{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !in.ReportKind.Valid() {
		return repository.ExportJob{}, fmt.Errorf("%w: unsupported reportKind %q", domain.ErrValidation, in.ReportKind)
	}

	reqAccess := readHumanReq
	if in.ReportKind.RequiresAnalyticsRead() {
		reqAccess = analyticsHumanReq
	}

	jobID, err := uuid.NewV7()
	if err != nil {
		return repository.ExportJob{}, fmt.Errorf("generate export job id: %w", err)
	}

	now := s.now().UTC()
	var saved repository.ExportJob
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		// Enforce RBAC before optional parameter checks and backend storage/PDF availability checks.
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, reqAccess); err != nil {
			return err
		}
		if !in.Format.Valid() {
			return fmt.Errorf("%w: unsupported format %q", domain.ErrValidation, in.Format)
		}
		if !in.ReportKind.SupportsFormat(in.Format) {
			return fmt.Errorf("%w: reportKind %q does not support format %q", domain.ErrValidation, in.ReportKind, in.Format)
		}
		if in.Params.Delimiter != "" && !in.Params.Delimiter.Valid() {
			return fmt.Errorf("%w: unsupported csv delimiter %q", domain.ErrValidation, in.Params.Delimiter)
		}
		if in.Params.Delimiter == "" {
			in.Params.Delimiter = domain.DelimiterComma
		}
		if in.ReportKind == domain.ReportABCClassification {
			if in.Params.WindowDays == 0 {
				in.Params.WindowDays = 90
			}
			if in.Params.WindowDays != 90 && in.Params.WindowDays != 180 {
				return fmt.Errorf("%w: windowDays must be 90 or 180", domain.ErrValidation)
			}
		}
		if in.Params.From != nil && in.Params.To != nil && in.Params.From.After(*in.Params.To) {
			return fmt.Errorf("%w: from must be <= to", domain.ErrValidation)
		}
		if s.mediaStore == nil || !s.mediaStore.StorageAvailable() {
			return domain.ErrStorageUnavailable
		}
		if in.Format == domain.FormatPDF && s.pdfClient == nil {
			return domain.ErrPDFUnavailable
		}
		paramsBytes, err := json.Marshal(in.Params)
		if err != nil {
			return fmt.Errorf("marshal export params: %w", err)
		}
		saved, err = s.repo.InsertJob(ctx, tx, repository.ExportJob{
			ID:              jobID,
			WorkspaceID:     workspaceID,
			ReportKind:      in.ReportKind,
			Format:          in.Format,
			ParamsJSON:      paramsBytes,
			CreatedByUserID: principal.UserID,
			CreatedAt:       now,
		})
		if err != nil {
			return err
		}
		entID := saved.ID
		uid := principal.UserID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &uid,
			EventType:   "export.queued",
			EntityType:  "export_job",
			EntityID:    &entID,
			Metadata: map[string]any{
				"reportKind": string(saved.ReportKind),
				"format":     string(saved.Format),
			},
			OccurredAt: now,
		})
	})
	if err != nil {
		return repository.ExportJob{}, err
	}

	s.WakeWorker()
	return saved, nil
}

// GetExportJob loads an export job while enforcing analytics_read vs inventory_read RBAC.
func (s *Service) GetExportJob(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, jobID uuid.UUID,
) (repository.ExportJob, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return repository.ExportJob{}, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return repository.ExportJob{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(jobID) {
		return repository.ExportJob{}, fmt.Errorf("%w: workspaceId and jobId must be valid UUIDv7", domain.ErrValidation)
	}

	var job repository.ExportJob
	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, anyExportReadReq)
		if err != nil {
			return err
		}
		loaded, err := s.repo.GetJobByID(ctx, tx, workspaceID, jobID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			return fmt.Errorf("load export job: %w", err)
		}
		if loaded.ReportKind.RequiresAnalyticsRead() {
			if !wsCtx.HasPermission(wsdomain.PermAnalyticsRead) {
				return wsdomain.ErrForbidden
			}
		} else if !wsCtx.HasPermission(wsdomain.PermInventoryRead) {
			return wsdomain.ErrForbidden
		}
		job = loaded
		return nil
	})
	if err != nil {
		return repository.ExportJob{}, err
	}
	return job, nil
}

// PresignExportDownload issues a short-TTL Garage GET URL for a completed export job after RBAC verification.
func (s *Service) PresignExportDownload(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, jobID uuid.UUID,
) (mediaapp.PresignDownloadResult, error) {
	job, err := s.GetExportJob(ctx, principal, workspaceID, jobID)
	if err != nil {
		return mediaapp.PresignDownloadResult{}, err
	}
	if s.mediaStore == nil || !s.mediaStore.StorageAvailable() {
		return mediaapp.PresignDownloadResult{}, domain.ErrStorageUnavailable
	}
	if job.Status != domain.JobStatusCompleted || job.ResultMediaID == nil {
		return mediaapp.PresignDownloadResult{}, fmt.Errorf("%w: export job is not ready for download (status=%s)", domain.ErrValidation, job.Status)
	}
	return s.mediaStore.PresignReadyAssetDownload(ctx, workspaceID, *job.ResultMediaID, []mediadomain.Purpose{mediadomain.PurposeExportReport})
}

func buildRestockOrderDoc(wsName string, rec repository.RestockOrderRecord, now time.Time) exportpdf.RestockOrderDoc {
	orderedAt := rec.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
	if rec.OrderedAt != nil {
		orderedAt = rec.OrderedAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	notes := ""
	if rec.Notes != nil {
		notes = *rec.Notes
	}

	var (
		currency  string
		totalCents int64
		hasCost   bool
	)
	lines := make([]exportpdf.RestockOrderLineDoc, 0, len(rec.Items))
	for _, it := range rec.Items {
		unitCostStr := "-"
		lineTotalStr := "-"
		if it.UnitCost != nil {
			unitCostStr = *it.UnitCost
			if it.Currency != nil && currency == "" {
				currency = *it.Currency
			}
			if c, err := domain.ParseDecimalToCents(*it.UnitCost); err == nil {
				lineCents := c * int64(it.RequestedQty)
				totalCents += lineCents
				hasCost = true
				lineTotalStr = domain.FormatCents(lineCents)
			}
		}
		lines = append(lines, exportpdf.RestockOrderLineDoc{
			SKU:          it.SKU,
			ItemName:     it.ItemName,
			LocationName: it.LocationName,
			RequestedQty: it.RequestedQty,
			ReceivedQty:  it.ReceivedQty,
			UnitCost:     unitCostStr,
			LineTotal:    lineTotalStr,
		})
	}
	totalAmount := ""
	if hasCost {
		totalAmount = domain.FormatCents(totalCents)
	}

	return exportpdf.RestockOrderDoc{
		Meta: exportpdf.HeaderFooterMeta{
			WorkspaceName: wsName,
			GeneratedAt:   now.UTC().Format("2006-01-02 15:04 UTC"),
		},
		OrderID:        rec.OrderID.String(),
		Status:         rec.Status,
		SupplierName:   rec.SupplierName,
		SupplierPhone:  rec.SupplierPhone,
		SupplierEmail:  rec.SupplierEmail,
		OrderedAt:      orderedAt,
		BlindReceiving: rec.BlindReceiving,
		Currency:       currency,
		TotalAmount:    totalAmount,
		Notes:          notes,
		Items:          lines,
	}
}

func (s *Service) buildWeeklyKPIsDoc(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	wsName string,
) (exportpdf.WeeklyKPIsDoc, error) {
	kpis, err := s.analytics.WeeklyKPIs(ctx, principal, workspaceID)
	if err != nil {
		return exportpdf.WeeklyKPIsDoc{}, err
	}
	abc, err := s.analytics.ABC(ctx, principal, workspaceID, 90)
	if err != nil {
		return exportpdf.WeeklyKPIsDoc{}, err
	}
	rep, err := s.analytics.ReplenishmentRecommendations(ctx, principal, workspaceID)
	if err != nil {
		return exportpdf.WeeklyKPIsDoc{}, err
	}

	doh := "N/D"
	if kpis.DaysOfInventoryOnHand != nil {
		doh = *kpis.DaysOfInventoryOnHand
	}
	gmroi := "N/D"
	if kpis.GMROI != nil {
		gmroi = *kpis.GMROI
	}

	abcRows := make([]exportpdf.ABCRowDoc, 0, len(abc.Items))
	for _, it := range abc.Items {
		sku := ""
		if it.SKU != nil {
			sku = *it.SKU
		}
		abcRows = append(abcRows, exportpdf.ABCRowDoc{
			Class:            string(it.Class),
			SKU:              sku,
			ItemName:         it.Name,
			ConsumptionQty:   int(it.TotalOutflowQty),
			ConsumptionValue: it.ConsumptionValue,
			CumulativePct:    it.CumulativeSharePct,
		})
		if len(abcRows) >= 100 {
			break
		}
	}

	repRows := make([]exportpdf.ReplenishmentRowDoc, 0, len(rep))
	for _, it := range rep {
		sku := ""
		if it.SKU != nil {
			sku = *it.SKU
		}
		eoq := "-"
		if it.RecommendedOrderQty != nil {
			eoq = strconv.Itoa(*it.RecommendedOrderQty)
		}
		repRows = append(repRows, exportpdf.ReplenishmentRowDoc{
			SKU:          sku,
			ItemName:     it.Name,
			Category:     it.Category,
			QtyAvailable: int(it.CurrentQty),
			SuggestedROP: it.RecommendedMinStock,
			SuggestedEOQ: eoq,
		})
		if len(repRows) >= 100 {
			break
		}
	}

	return exportpdf.WeeklyKPIsDoc{
		Meta: exportpdf.HeaderFooterMeta{
			WorkspaceName: wsName,
			GeneratedAt:   s.now().UTC().Format("2006-01-02 15:04 UTC"),
		},
		WindowDays:           90,
		Currency:             kpis.Currency,
		DOHDays:              doh,
		CategoryAStockoutPct: kpis.CategoryAStockoutPct,
		DeadStockSKUs:        kpis.DeadStockCount,
		DeadStockValue:       kpis.DeadStockValue,
		GMROI:                gmroi,
		ABCRows:              abcRows,
		ReplenishmentRows:    repRows,
	}, nil
}
