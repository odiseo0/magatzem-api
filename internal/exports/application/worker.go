package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	analyticsdomain "github.com/odiseo0/magatzem-api/internal/analytics/domain"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	"github.com/odiseo0/magatzem-api/internal/exports/excel"
	exportpdf "github.com/odiseo0/magatzem-api/internal/exports/pdf"
	"github.com/odiseo0/magatzem-api/internal/exports/repository"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

// WakeWorker signals the bounded background worker pool that a queued export job is ready.
func (s *Service) WakeWorker() {
	if s == nil || s.wakeCh == nil {
		return
	}
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

// StartWorker recovers any export jobs stuck in 'running' from a prior crash
// and spawns bounded background goroutines draining cleanly when ctx is canceled.
func (s *Service) StartWorker(ctx context.Context, workers int, logger *slog.Logger) {
	if s == nil || s.pool == nil || s.repo == nil {
		return
	}
	if workers < 1 {
		workers = 2
	}

	recCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if recovered, err := s.repo.RecoverStuckRunningJobs(recCtx, s.pool, s.now().UTC()); err != nil && logger != nil {
		logger.Error("recover stuck export jobs", slog.String("error", err.Error()))
	} else if recovered > 0 && logger != nil {
		logger.Info("recovered stuck export jobs", slog.Int64("count", recovered))
	}
	cancel()

	for i := 0; i < workers; i++ {
		s.workerWg.Add(1)
		go func() {
			defer s.workerWg.Done()
			ticker := time.NewTicker(1 * time.Second)
			defer ticker.Stop()

			for {
				for {
					if ctx.Err() != nil {
						return
					}
					claimed, err := s.ProcessNextJob(ctx)
					if err != nil && logger != nil && !errors.Is(err, context.Canceled) {
						logger.Error("process export job", slog.String("error", err.Error()))
					}
					if !claimed {
						break
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-s.wakeCh:
				case <-ticker.C:
				}
			}
		}()
	}
}

// WaitWorker blocks until all background export workers have finished draining.
func (s *Service) WaitWorker() {
	if s != nil {
		s.workerWg.Wait()
	}
}

// ProcessNextJob claims one queued export job via FOR UPDATE SKIP LOCKED and executes it.
// Returns claimed=true if a job was claimed and processed.
func (s *Service) ProcessNextJob(ctx context.Context) (bool, error) {
	if err := s.ensureCoreDeps(); err != nil {
		return false, err
	}

	var (
		job     repository.ExportJob
		claimed bool
	)
	err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		job, claimed, err = s.repo.ClaimNextQueuedJob(ctx, tx, s.now().UTC())
		return err
	})
	if err != nil || !claimed {
		return claimed, err
	}

	// Execute with a decoupled bounded context so graceful shutdown drains active jobs cleanly.
	jobCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()

	if execErr := s.executeExportJob(jobCtx, job); execErr != nil {
		msg := sanitizeJobError(execErr)
		failCtx, cancelFail := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancelFail()
		if markErr := db.WithTx(failCtx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			_, err := s.repo.MarkFailed(ctx, tx, job.WorkspaceID, job.ID, msg, s.now().UTC())
			return err
		}); markErr != nil {
			slog.Default().Error("exports worker failed to mark job failed", "job_id", job.ID, "workspace_id", job.WorkspaceID, "error", markErr)
		}
		return true, execErr
	}
	return true, nil
}

func (s *Service) executeExportJob(ctx context.Context, job repository.ExportJob) error {
	if s.mediaStore == nil || !s.mediaStore.StorageAvailable() {
		return domain.ErrStorageUnavailable
	}
	if job.Format == domain.FormatPDF && s.pdfClient == nil {
		return domain.ErrPDFUnavailable
	}

	var params CreateExportParams
	if len(job.ParamsJSON) > 0 {
		if err := json.Unmarshal(job.ParamsJSON, &params); err != nil {
			return fmt.Errorf("invalid export params: %w", err)
		}
	}
	if params.Delimiter == "" {
		params.Delimiter = domain.DelimiterComma
	}

	principal := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: job.CreatedByUserID}
	reqAccess := readHumanReq
	if job.ReportKind.RequiresAnalyticsRead() {
		reqAccess = analyticsHumanReq
	}

	fileBytes, rowCount, err := s.buildExportPayload(ctx, principal, reqAccess, job, params)
	if err != nil {
		return err
	}

	asset, err := s.mediaStore.StoreServerAsset(
		ctx,
		job.WorkspaceID,
		job.CreatedByUserID,
		mediadomain.PurposeExportReport,
		job.Format.MimeType(),
		fileBytes,
		"export.completed",
	)
	if err != nil {
		return err
	}

	now := s.now().UTC()
	expiresAt := now.Add(domain.ExportReportRetentionDays * 24 * time.Hour)
	return db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.repo.MarkCompleted(ctx, tx, job.WorkspaceID, job.ID, asset.ID, rowCount, now, expiresAt); err != nil {
			return err
		}
		entID := job.ID
		uid := job.CreatedByUserID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: job.WorkspaceID,
			ActorUserID: &uid,
			EventType:   "export.completed",
			EntityType:  "export_job",
			EntityID:    &entID,
			Metadata: map[string]any{
				"reportKind":    string(job.ReportKind),
				"format":        string(job.Format),
				"resultMediaId": asset.ID.String(),
				"rowCount":      rowCount,
			},
			OccurredAt: now,
		})
	})
}

func (s *Service) buildExportPayload(
	ctx context.Context,
	principal authdomain.Principal,
	reqAccess wsdomain.AccessRequirement,
	job repository.ExportJob,
	params CreateExportParams,
) ([]byte, int, error) {
	switch job.ReportKind {
	case domain.ReportInventoryStock:
		var (
			wsName string
			rows   []repository.InventoryStockRecord
		)
		if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, job.WorkspaceID, reqAccess)
			if err != nil {
				return err
			}
			wsName = wsCtx.Name
			rowLimit := 50000
			if job.Format == domain.FormatPDF {
				rowLimit = domain.MaxPDFTableRows
			}
			rows, err = s.repo.ListInventoryStockRows(ctx, tx, job.WorkspaceID, rowLimit)
			return err
		}); err != nil {
			return nil, 0, err
		}
		b, err := s.renderInventoryStock(ctx, wsName, rows, job.Format, params.Delimiter)
		return b, len(rows), err

	case domain.ReportKardexMovements:
		var (
			wsName string
			rows   []repository.KardexRecord
		)
		if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, job.WorkspaceID, reqAccess)
			if err != nil {
				return err
			}
			wsName = wsCtx.Name
			rowLimit := 50000
			if job.Format == domain.FormatPDF {
				rowLimit = domain.MaxPDFTableRows
			}
			rows, err = s.repo.ListKardexMovementRows(ctx, tx, job.WorkspaceID, params.From, params.To, rowLimit)
			return err
		}); err != nil {
			return nil, 0, err
		}
		b, err := s.renderKardex(ctx, wsName, rows, job.Format, params)
		return b, len(rows), err

	case domain.ReportCatalogVisual:
		var (
			wsName string
			items  []repository.CatalogVisualRecord
		)
		if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, job.WorkspaceID, reqAccess)
			if err != nil {
				return err
			}
			wsName = wsCtx.Name
			items, err = s.repo.ListCatalogVisualItems(ctx, tx, job.WorkspaceID, domain.MaxCatalogVisualImages)
			return err
		}); err != nil {
			return nil, 0, err
		}
		// Download local thumbnails strictly outside any DB transaction.
		visualItems := make([]exportpdf.CatalogVisualItemInput, 0, len(items))
		var totalImgBytes int
		for _, it := range items {
			v := exportpdf.CatalogVisualItemInput{
				SKU:       it.SKU,
				Barcode:   it.Barcode,
				Name:      it.Name,
				Category:  it.Category,
				ItemKind:  it.ItemKind,
				BaseUnit:  it.BaseUnit,
				QtyOnHand: it.QtyOnHand,
				UnitPrice: it.UnitPrice,
				Currency:  it.Currency,
			}
			if it.PhotoMediaID != nil && totalImgBytes < exportpdf.MaxVisualTotalAssetsBytes {
				rc, asset, err := s.mediaStore.GetReadyAssetObject(
					ctx,
					job.WorkspaceID,
					*it.PhotoMediaID,
					[]mediadomain.Purpose{mediadomain.PurposeItemPhoto},
					exportpdf.MaxVisualImageBytes,
				)
				if err == nil {
					imgBytes, readErr := io.ReadAll(io.LimitReader(rc, exportpdf.MaxVisualImageBytes+1))
					_ = rc.Close()
					if readErr == nil && len(imgBytes) <= exportpdf.MaxVisualImageBytes && totalImgBytes+len(imgBytes) <= exportpdf.MaxVisualTotalAssetsBytes {
						// Only embed Chromium-safe raster MIME types; skip formats like image/heic cleanly.
						switch asset.MimeType {
						case "image/jpeg", "image/png", "image/webp":
							v.PhotoBytes = imgBytes
							v.PhotoMimeType = asset.MimeType
							totalImgBytes += len(imgBytes)
						}
					}
				}
			}
			visualItems = append(visualItems, v)
		}
		req, err := s.pdfTpl.BuildCatalogVisual(exportpdf.CatalogVisualDoc{
			Meta:  exportpdf.HeaderFooterMeta{WorkspaceName: wsName, GeneratedAt: s.now().UTC().Format("2006-01-02 15:04 UTC")},
			Items: visualItems,
		}, false)
		if err != nil {
			return nil, 0, err
		}
		pdfBytes, err := s.pdfClient.RenderHTML(ctx, req)
		return pdfBytes, len(items), err

	case domain.ReportABCClassification:
		if s.analytics == nil {
			return nil, 0, errors.New("analytics reader is not configured")
		}
		win := params.WindowDays
		if win == 0 {
			win = 90
		}
		abc, err := s.analytics.ABC(ctx, principal, job.WorkspaceID, win)
		if err != nil {
			return nil, 0, err
		}
		b, err := s.renderABC(ctx, principal, job.WorkspaceID, abc, job.Format, params.Delimiter)
		return b, len(abc.Items), err

	case domain.ReportReplenishment:
		if s.analytics == nil {
			return nil, 0, errors.New("analytics reader is not configured")
		}
		rep, err := s.analytics.ReplenishmentRecommendations(ctx, principal, job.WorkspaceID)
		if err != nil {
			return nil, 0, err
		}
		b, err := s.renderReplenishment(ctx, principal, job.WorkspaceID, rep, job.Format, params.Delimiter)
		return b, len(rep), err

	case domain.ReportWeeklyKPIs:
		if s.analytics == nil {
			return nil, 0, errors.New("analytics reader is not configured")
		}
		var wsName string
		if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, job.WorkspaceID, reqAccess)
			if err != nil {
				return err
			}
			wsName = wsCtx.Name
			return nil
		}); err != nil {
			return nil, 0, err
		}
		doc, err := s.buildWeeklyKPIsDoc(ctx, principal, job.WorkspaceID, wsName)
		if err != nil {
			return nil, 0, err
		}
		if job.Format == domain.FormatPDF {
			req, err := s.pdfTpl.BuildWeeklyKPIs(doc, false)
			if err != nil {
				return nil, 0, err
			}
			b, err := s.pdfClient.RenderHTML(ctx, req)
			return b, len(doc.ABCRows) + len(doc.ReplenishmentRows), err
		}
		b, err := renderWeeklyKPIsTabular(doc, job.Format, params.Delimiter)
		return b, len(doc.ABCRows) + len(doc.ReplenishmentRows), err

	default:
		return nil, 0, fmt.Errorf("%w: unsupported reportKind %q", domain.ErrValidation, job.ReportKind)
	}
}

func (s *Service) renderInventoryStock(
	ctx context.Context,
	wsName string,
	rows []repository.InventoryStockRecord,
	format domain.ExportFormat,
	delim domain.CSVDelimiter,
) ([]byte, error) {
	if format == domain.FormatPDF {
		pdfRows := make([]exportpdf.InventoryStockRowDoc, 0, len(rows))
		for _, r := range rows {
			pdfRows = append(pdfRows, exportpdf.InventoryStockRowDoc{
				SKU:          r.SKU,
				ItemName:     r.ItemName,
				ItemKind:     r.ItemKind,
				Category:     r.Category,
				LocationCode: r.Location,
				Qty:          r.Qty,
				BatchCode:    r.BatchCode,
				ExpiresAt:    r.ExpiresAt,
				BatchStatus:  r.BatchStatus,
				UnitCost:     r.UnitCost,
			})
		}
		req, err := s.pdfTpl.BuildInventoryStock(exportpdf.InventoryStockDoc{
			Meta: exportpdf.HeaderFooterMeta{WorkspaceName: wsName, GeneratedAt: s.now().UTC().Format("2006-01-02 15:04 UTC")},
			Rows: pdfRows,
		}, false)
		if err != nil {
			return nil, err
		}
		return s.pdfClient.RenderHTML(ctx, req)
	}

	headers := []string{"sku", "barcode", "item_name", "item_kind", "category", "base_unit", "location_code", "qty", "batch_code", "expires_at", "batch_status", "unit_cost", "currency"}
	if format == domain.FormatCSV {
		csvRows := make([][]excel.CSVCell, 0, len(rows))
		for _, r := range rows {
			csvRows = append(csvRows, []excel.CSVCell{
				{Value: r.SKU}, {Value: r.Barcode}, {Value: r.ItemName}, {Value: r.ItemKind},
				{Value: r.Category}, {Value: r.BaseUnit}, {Value: r.Location},
				{Value: strconv.Itoa(r.Qty), Numeric: true},
				{Value: r.BatchCode}, {Value: r.ExpiresAt}, {Value: r.BatchStatus},
				{Value: r.UnitCost, Numeric: r.UnitCost != ""},
				{Value: r.Currency},
			})
		}
		return excel.WriteCSV(headers, csvRows, delim.Rune())
	}

	xlRows := make([][]excel.CellValue, 0, len(rows))
	for _, r := range rows {
		xlRows = append(xlRows, []excel.CellValue{
			excel.CodeCell(r.SKU), excel.CodeCell(r.Barcode), excel.TextCell(r.ItemName), excel.TextCell(r.ItemKind),
			excel.TextCell(r.Category), excel.TextCell(r.BaseUnit), excel.CodeCell(r.Location),
			excel.IntCell(int64(r.Qty)),
			excel.CodeCell(r.BatchCode), excel.TextCell(r.ExpiresAt), excel.TextCell(r.BatchStatus),
			excel.TextCell(r.UnitCost), excel.TextCell(r.Currency),
		})
	}
	return excel.WriteWorkbookStream(excel.SheetSpec{
		Name: "inventory_stock",
		Columns: []excel.ColumnSpec{
			{Header: "sku", IsTextCode: true},
			{Header: "barcode", IsTextCode: true},
			{Header: "item_name", Width: 28},
			{Header: "item_kind"},
			{Header: "category"},
			{Header: "base_unit", Width: 12},
			{Header: "location_code", IsTextCode: true},
			{Header: "qty", Width: 12},
			{Header: "batch_code", IsTextCode: true},
			{Header: "expires_at", Width: 14},
			{Header: "batch_status", Width: 14},
			{Header: "unit_cost", Width: 14, IsTextCode: true},
			{Header: "currency", Width: 10},
		},
		Rows: xlRows,
	})
}

func (s *Service) renderKardex(
	ctx context.Context,
	wsName string,
	rows []repository.KardexRecord,
	format domain.ExportFormat,
	params CreateExportParams,
) ([]byte, error) {
	if format == domain.FormatPDF {
		rangeLabel := "Histórico completo"
		if params.From != nil || params.To != nil {
			fromStr, toStr := "...", "..."
			if params.From != nil {
				fromStr = params.From.UTC().Format("2006-01-02")
			}
			if params.To != nil {
				toStr = params.To.UTC().Format("2006-01-02")
			}
			rangeLabel = fromStr + " .. " + toStr
		}
		pdfRows := make([]exportpdf.KardexRowDoc, 0, len(rows))
		for _, r := range rows {
			pdfRows = append(pdfRows, exportpdf.KardexRowDoc{
				OccurredAt:    r.OccurredAt,
				SKU:           r.SKU,
				ItemName:      r.ItemName,
				LocationCode:  r.LocationCode,
				BatchCode:     r.BatchCode,
				MovementKind:  r.MovementKind,
				CaptureMethod: r.CaptureMethod,
				QtyDelta:      r.QtyDelta,
				QtyBefore:     r.QtyBefore,
				QtyAfter:      r.QtyAfter,
				UnitCost:      r.UnitCost,
				Reason:        r.Reason,
			})
		}
		req, err := s.pdfTpl.BuildKardex(exportpdf.KardexDoc{
			Meta:       exportpdf.HeaderFooterMeta{WorkspaceName: wsName, GeneratedAt: s.now().UTC().Format("2006-01-02 15:04 UTC")},
			RangeLabel: rangeLabel,
			Rows:       pdfRows,
		}, false)
		if err != nil {
			return nil, err
		}
		return s.pdfClient.RenderHTML(ctx, req)
	}

	headers := []string{"occurred_at", "sku", "item_name", "location_code", "batch_code", "movement_kind", "capture_method", "qty_delta", "qty_before", "qty_after", "unit_cost", "currency", "reason"}
	if format == domain.FormatCSV {
		csvRows := make([][]excel.CSVCell, 0, len(rows))
		for _, r := range rows {
			csvRows = append(csvRows, []excel.CSVCell{
				{Value: r.OccurredAt}, {Value: r.SKU}, {Value: r.ItemName}, {Value: r.LocationCode},
				{Value: r.BatchCode}, {Value: r.MovementKind}, {Value: r.CaptureMethod},
				{Value: strconv.Itoa(r.QtyDelta), Numeric: true},
				{Value: strconv.Itoa(r.QtyBefore), Numeric: true},
				{Value: strconv.Itoa(r.QtyAfter), Numeric: true},
				{Value: r.UnitCost, Numeric: r.UnitCost != ""},
				{Value: r.Currency}, {Value: r.Reason},
			})
		}
		return excel.WriteCSV(headers, csvRows, params.Delimiter.Rune())
	}

	xlRows := make([][]excel.CellValue, 0, len(rows))
	for _, r := range rows {
		xlRows = append(xlRows, []excel.CellValue{
			excel.TextCell(r.OccurredAt), excel.CodeCell(r.SKU), excel.TextCell(r.ItemName), excel.CodeCell(r.LocationCode),
			excel.CodeCell(r.BatchCode), excel.TextCell(r.MovementKind), excel.TextCell(r.CaptureMethod),
			excel.IntCell(int64(r.QtyDelta)), excel.IntCell(int64(r.QtyBefore)), excel.IntCell(int64(r.QtyAfter)),
			excel.TextCell(r.UnitCost), excel.TextCell(r.Currency), excel.TextCell(r.Reason),
		})
	}
	return excel.WriteWorkbookStream(excel.SheetSpec{
		Name: "kardex",
		Columns: []excel.ColumnSpec{
			{Header: "occurred_at", Width: 20},
			{Header: "sku", IsTextCode: true},
			{Header: "item_name", Width: 26},
			{Header: "location_code", IsTextCode: true},
			{Header: "batch_code", IsTextCode: true},
			{Header: "movement_kind", Width: 22},
			{Header: "capture_method", Width: 16},
			{Header: "qty_delta", Width: 12},
			{Header: "qty_before", Width: 12},
			{Header: "qty_after", Width: 12},
			{Header: "unit_cost", Width: 14, IsTextCode: true},
			{Header: "currency", Width: 10},
			{Header: "reason", Width: 28},
		},
		Rows: xlRows,
	})
}

func (s *Service) renderABC(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	abc analyticsdomain.ABCClassificationResult,
	format domain.ExportFormat,
	delim domain.CSVDelimiter,
) ([]byte, error) {
	if format == domain.FormatPDF {
		var wsName string
		if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, analyticsHumanReq)
			if err != nil {
				return err
			}
			wsName = wsCtx.Name
			return nil
		}); err != nil {
			return nil, err
		}
		kpis, err := s.analytics.WeeklyKPIs(ctx, principal, workspaceID)
		if err != nil {
			return nil, err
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
		}
		doh, gmroi := "N/D", "N/D"
		if kpis.DaysOfInventoryOnHand != nil {
			doh = *kpis.DaysOfInventoryOnHand
		}
		if kpis.GMROI != nil {
			gmroi = *kpis.GMROI
		}
		req, err := s.pdfTpl.BuildWeeklyKPIs(exportpdf.WeeklyKPIsDoc{
			Meta: exportpdf.HeaderFooterMeta{
				WorkspaceName: wsName,
				DocTitle:      fmt.Sprintf("Clasificación ABC (%d días)", abc.WindowDays),
				GeneratedAt:   s.now().UTC().Format("2006-01-02 15:04 UTC"),
			},
			WindowDays:           abc.WindowDays,
			Currency:             abc.Currency,
			DOHDays:              doh,
			CategoryAStockoutPct: kpis.CategoryAStockoutPct,
			DeadStockSKUs:        kpis.DeadStockCount,
			DeadStockValue:       kpis.DeadStockValue,
			GMROI:                gmroi,
			ABCRows:              abcRows,
		}, false)
		if err != nil {
			return nil, err
		}
		return s.pdfClient.RenderHTML(ctx, req)
	}

	headers := []string{"class", "sku", "name", "category", "outflow_qty", "consumption_value", "share_pct", "cumulative_pct", "current_qty", "min_stock"}
	if format == domain.FormatCSV {
		csvRows := make([][]excel.CSVCell, 0, len(abc.Items))
		for _, it := range abc.Items {
			sku := ""
			if it.SKU != nil {
				sku = *it.SKU
			}
			csvRows = append(csvRows, []excel.CSVCell{
				{Value: string(it.Class)}, {Value: sku}, {Value: it.Name}, {Value: it.Category},
				{Value: strconv.FormatInt(it.TotalOutflowQty, 10), Numeric: true},
				{Value: it.ConsumptionValue, Numeric: true},
				{Value: it.ValueSharePct, Numeric: true},
				{Value: it.CumulativeSharePct, Numeric: true},
				{Value: strconv.FormatInt(it.CurrentQty, 10), Numeric: true},
				{Value: strconv.Itoa(it.MinStock), Numeric: true},
			})
		}
		return excel.WriteCSV(headers, csvRows, delim.Rune())
	}

	xlRows := make([][]excel.CellValue, 0, len(abc.Items))
	for _, it := range abc.Items {
		sku := ""
		if it.SKU != nil {
			sku = *it.SKU
		}
		xlRows = append(xlRows, []excel.CellValue{
			excel.TextCell(string(it.Class)), excel.CodeCell(sku), excel.TextCell(it.Name), excel.TextCell(it.Category),
			excel.IntCell(it.TotalOutflowQty),
			excel.TextCell(it.ConsumptionValue), excel.TextCell(it.ValueSharePct), excel.TextCell(it.CumulativeSharePct),
			excel.IntCell(it.CurrentQty), excel.IntCell(int64(it.MinStock)),
		})
	}
	return excel.WriteWorkbookStream(excel.SheetSpec{
		Name: "abc_classification",
		Columns: []excel.ColumnSpec{
			{Header: "class", Width: 10},
			{Header: "sku", IsTextCode: true},
			{Header: "name", Width: 28},
			{Header: "category", Width: 18},
			{Header: "outflow_qty", Width: 14},
			{Header: "consumption_value", Width: 18, IsTextCode: true},
			{Header: "share_pct", Width: 12},
			{Header: "cumulative_pct", Width: 14},
			{Header: "current_qty", Width: 12},
			{Header: "min_stock", Width: 12},
		},
		Rows: xlRows,
	})
}

func (s *Service) renderReplenishment(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	rep []analyticsdomain.ReplenishmentRecommendation,
	format domain.ExportFormat,
	delim domain.CSVDelimiter,
) ([]byte, error) {
	if format == domain.FormatPDF {
		var wsName string
		if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			wsCtx, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, analyticsHumanReq)
			if err != nil {
				return err
			}
			wsName = wsCtx.Name
			return nil
		}); err != nil {
			return nil, err
		}
		kpis, err := s.analytics.WeeklyKPIs(ctx, principal, workspaceID)
		if err != nil {
			return nil, err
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
		}
		doh, gmroi := "N/D", "N/D"
		if kpis.DaysOfInventoryOnHand != nil {
			doh = *kpis.DaysOfInventoryOnHand
		}
		if kpis.GMROI != nil {
			gmroi = *kpis.GMROI
		}
		req, err := s.pdfTpl.BuildWeeklyKPIs(exportpdf.WeeklyKPIsDoc{
			Meta: exportpdf.HeaderFooterMeta{
				WorkspaceName: wsName,
				DocTitle:      "Recomendaciones de Reposición (ROP / EOQ)",
				GeneratedAt:   s.now().UTC().Format("2006-01-02 15:04 UTC"),
			},
			WindowDays:           90,
			Currency:             kpis.Currency,
			DOHDays:              doh,
			CategoryAStockoutPct: kpis.CategoryAStockoutPct,
			DeadStockSKUs:        kpis.DeadStockCount,
			DeadStockValue:       kpis.DeadStockValue,
			GMROI:                gmroi,
			ReplenishmentRows:    repRows,
		}, false)
		if err != nil {
			return nil, err
		}
		return s.pdfClient.RenderHTML(ctx, req)
	}

	headers := []string{"sku", "name", "category", "daily_consumption", "lead_time_days", "safety_stock_days", "current_qty", "current_min_stock", "recommended_min_stock", "recommended_eoq"}
	if format == domain.FormatCSV {
		csvRows := make([][]excel.CSVCell, 0, len(rep))
		for _, it := range rep {
			sku := ""
			if it.SKU != nil {
				sku = *it.SKU
			}
			eoq := ""
			if it.RecommendedOrderQty != nil {
				eoq = strconv.Itoa(*it.RecommendedOrderQty)
			}
			csvRows = append(csvRows, []excel.CSVCell{
				{Value: sku}, {Value: it.Name}, {Value: it.Category},
				{Value: it.DailyConsumption, Numeric: true},
				{Value: strconv.Itoa(it.LeadTimeDays), Numeric: true},
				{Value: strconv.Itoa(it.SafetyStockDays), Numeric: true},
				{Value: strconv.FormatInt(it.CurrentQty, 10), Numeric: true},
				{Value: strconv.Itoa(it.CurrentMinStock), Numeric: true},
				{Value: strconv.Itoa(it.RecommendedMinStock), Numeric: true},
				{Value: eoq, Numeric: eoq != ""},
			})
		}
		return excel.WriteCSV(headers, csvRows, delim.Rune())
	}

	xlRows := make([][]excel.CellValue, 0, len(rep))
	for _, it := range rep {
		sku := ""
		if it.SKU != nil {
			sku = *it.SKU
		}
		eoq := ""
		if it.RecommendedOrderQty != nil {
			eoq = strconv.Itoa(*it.RecommendedOrderQty)
		}
		xlRows = append(xlRows, []excel.CellValue{
			excel.CodeCell(sku), excel.TextCell(it.Name), excel.TextCell(it.Category),
			excel.TextCell(it.DailyConsumption),
			excel.IntCell(int64(it.LeadTimeDays)), excel.IntCell(int64(it.SafetyStockDays)),
			excel.IntCell(it.CurrentQty), excel.IntCell(int64(it.CurrentMinStock)),
			excel.IntCell(int64(it.RecommendedMinStock)), excel.TextCell(eoq),
		})
	}
	return excel.WriteWorkbookStream(excel.SheetSpec{
		Name: "replenishment",
		Columns: []excel.ColumnSpec{
			{Header: "sku", IsTextCode: true},
			{Header: "name", Width: 28},
			{Header: "category", Width: 18},
			{Header: "daily_consumption", Width: 18},
			{Header: "lead_time_days", Width: 14},
			{Header: "safety_stock_days", Width: 16},
			{Header: "current_qty", Width: 12},
			{Header: "current_min_stock", Width: 16},
			{Header: "recommended_min_stock", Width: 20},
			{Header: "recommended_eoq", Width: 16},
		},
		Rows: xlRows,
	})
}

func renderWeeklyKPIsTabular(doc exportpdf.WeeklyKPIsDoc, format domain.ExportFormat, delim domain.CSVDelimiter) ([]byte, error) {
	headers := []string{"metric", "value", "currency", "window_days"}
	rows := [][]string{
		{"doh_days", doc.DOHDays, doc.Currency, strconv.Itoa(doc.WindowDays)},
		{"category_a_stockout_pct", doc.CategoryAStockoutPct, doc.Currency, strconv.Itoa(doc.WindowDays)},
		{"dead_stock_skus", strconv.Itoa(doc.DeadStockSKUs), doc.Currency, strconv.Itoa(doc.WindowDays)},
		{"dead_stock_value", doc.DeadStockValue, doc.Currency, strconv.Itoa(doc.WindowDays)},
		{"gmroi", doc.GMROI, doc.Currency, strconv.Itoa(doc.WindowDays)},
	}
	if format == domain.FormatCSV {
		return excel.WriteCSVStrings(headers, rows, delim.Rune())
	}
	xlRows := make([][]excel.CellValue, 0, len(rows))
	for _, r := range rows {
		xlRows = append(xlRows, []excel.CellValue{
			excel.TextCell(r[0]), excel.TextCell(r[1]), excel.TextCell(r[2]), excel.TextCell(r[3]),
		})
	}
	return excel.WriteWorkbookStream(excel.SheetSpec{
		Name: "weekly_kpis",
		Columns: []excel.ColumnSpec{
			{Header: "metric", Width: 26},
			{Header: "value", Width: 18},
			{Header: "currency", Width: 10},
			{Header: "window_days", Width: 14},
		},
		Rows: xlRows,
	})
}

func sanitizeJobError(err error) string {
	switch {
	case errors.Is(err, wsdomain.ErrForbidden):
		return "Insufficient permissions to generate export."
	case errors.Is(err, domain.ErrPDFUnavailable):
		return "PDF rendering service is unavailable."
	case errors.Is(err, domain.ErrStorageUnavailable):
		return "Media storage is unavailable."
	default:
		msg := err.Error()
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return msg
	}
}
