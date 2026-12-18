package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/reader"
	"github.com/odiseo0/magatzem-api/internal/imports/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	rfidapp "github.com/odiseo0/magatzem-api/internal/rfid/application"
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
)

// CommitJob transitions a validated import job into committing state and signals the background worker.
// Calling CommitJob again on a job already committing, completed, or completed_with_errors is idempotent.
func (s *Service) CommitJob(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, jobID uuid.UUID,
) (repository.ImportJob, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return repository.ImportJob{}, err
	}
	if err := s.ensureCommitDeps(); err != nil {
		return repository.ImportJob{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(jobID) {
		return repository.ImportJob{}, fmt.Errorf("%w: workspaceId and jobId must be valid UUIDv7", domain.ErrValidation)
	}

	now := s.now().UTC()
	var (
		out          repository.ImportJob
		shouldSignal bool
	)
	if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		job, err := s.repo.GetJobForUpdate(ctx, tx, workspaceID, jobID)
		if err != nil {
			return err
		}

		switch job.Status {
		case domain.JobStatusCompleted, domain.JobStatusCompletedWithErrors, domain.JobStatusCommitting:
			out = job
			return nil
		case domain.JobStatusValidated:
			// allowed
		default:
			return fmt.Errorf("%w: import job must be validated before commit (current status=%q)", domain.ErrConflict, job.Status)
		}

		if job.CommitPolicy == domain.PolicyAllOrNothing && job.ErrorRows > 0 {
			return fmt.Errorf("%w: cannot commit all_or_nothing job while errorRows=%d > 0", domain.ErrValidation, job.ErrorRows)
		}
		if job.TotalRows > domain.MaxRowsFor(job.EntityKind, job.CommitPolicy) {
			return fmt.Errorf("%w: staged row count (%d) exceeds commit limit for (%s, %s)", domain.ErrValidation, job.TotalRows, job.EntityKind, job.CommitPolicy)
		}

		// Edge case: valid_only job with 0 valid rows and >0 error rows completes immediately without worker work.
		if job.ValidRows == 0 && job.CommitPolicy == domain.PolicyValidOnly {
			out, err = s.repo.CompleteJob(ctx, tx, workspaceID, jobID, domain.JobStatusCompletedWithErrors, 0, job.ErrorRows, job.ErrorRows, job.ErrorReportMediaID, nil, now)
			return err
		}

		out, err = s.repo.MarkJobCommitting(ctx, tx, workspaceID, jobID, nil, now)
		if err != nil {
			return err
		}
		shouldSignal = true

		entID := out.ID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &principal.UserID,
			EventType:   "import_job.commit_queued",
			EntityType:  "import_job",
			EntityID:    &entID,
			Metadata: map[string]any{
				"entityKind":   string(out.EntityKind),
				"importMode":   string(out.ImportMode),
				"commitPolicy": string(out.CommitPolicy),
				"validRows":    out.ValidRows,
			},
			OccurredAt: now,
		})
	}); err != nil {
		return repository.ImportJob{}, err
	}

	if shouldSignal {
		s.signalWorker()
	}
	return out, nil
}

// WakeWorker nudges the background import worker loop.
func (s *Service) WakeWorker() {
	if s != nil && s.wakeCh != nil {
		s.signalWorker()
	}
}

// StartWorker recovers any import jobs interrupted mid-commit from a prior process exit
// and spawns bounded background workers draining cleanly when ctx is canceled.
func (s *Service) StartWorker(ctx context.Context, workers int, logger *slog.Logger) {
	if s == nil || s.pool == nil || s.repo == nil {
		return
	}
	if workers < 1 {
		workers = 2
	}

	recCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if recovered, err := s.repo.RecoverStuckCommittingJobs(recCtx, s.pool, s.now().UTC()); err != nil && logger != nil {
		logger.Error("recover stuck import jobs", slog.String("error", err.Error()))
	} else if recovered > 0 && logger != nil {
		logger.Info("recovered stuck import jobs", slog.Int64("count", recovered))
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
						logger.Error("process import job", slog.String("error", err.Error()))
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

// WaitWorker blocks until all background import workers have drained.
func (s *Service) WaitWorker() {
	if s != nil {
		s.workerWg.Wait()
	}
}

// ProcessNextJob atomically claims one queued committing import job via FOR UPDATE SKIP LOCKED
// and executes it with a decoupled background timeout context.
func (s *Service) ProcessNextJob(ctx context.Context) (bool, error) {
	if err := s.ensureCommitDeps(); err != nil {
		return false, err
	}
	now := s.now().UTC()
	var (
		job     repository.ImportJob
		claimed bool
	)
	if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		job, claimed, err = s.repo.ClaimNextCommittingJob(ctx, tx, now)
		return err
	}); err != nil {
		return false, err
	}
	if !claimed {
		return false, nil
	}

	// Decouple per-job execution context from HTTP cancellation while honoring worker shutdown via WithoutCancel + generous cap.
	jobCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
	defer cancel()

	resJob, execErr := s.ProcessCommitJob(jobCtx, job.WorkspaceID, job.ID)
	if execErr != nil && (resJob.Status == "" || resJob.Status == domain.JobStatusCommitting) {
		s.markJobFailed(jobCtx, job.WorkspaceID, job.ID, job.CreatedByUserID, execErr.Error())
	}
	return true, execErr
}

func (s *Service) markJobFailed(ctx context.Context, workspaceID, jobID, actorUserID uuid.UUID, summary string) repository.ImportJob {
	// Always use a decoupled timeout so cancellation/deadline errors still finalize job state cleanly.
	failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	finishNow := s.now().UTC()
	var counts repository.RowStatusCounts
	if cntErr := db.WithTx(failCtx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		counts, err = s.repo.CountRowStatuses(ctx, tx, workspaceID, jobID)
		return err
	}); cntErr != nil {
		slog.Default().Error("imports markJobFailed count row statuses failed", "job_id", jobID, "workspace_id", workspaceID, "error", cntErr)
	}
	var failedJob repository.ImportJob
	if failErr := db.WithTx(failCtx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		failedJob, err = s.repo.FailJob(ctx, tx, workspaceID, jobID, counts.Committed, counts.Skipped, counts.Error, nil, summary, finishNow)
		if err != nil {
			return err
		}
		entID := failedJob.ID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &actorUserID,
			EventType:   "import_job.failed",
			EntityType:  "import_job",
			EntityID:    &entID,
			Metadata:    map[string]any{"error": summary},
			OccurredAt:  finishNow,
		})
	}); failErr != nil {
		slog.Default().Error("imports markJobFailed persist failed", "job_id", jobID, "workspace_id", workspaceID, "error", failErr)
	}
	return failedJob
}

type stagedCommitItem struct {
	row       repository.ImportJobRow
	locDepth  int
	sortKey   string
	itemID    uuid.UUID
	locID     uuid.UUID
	batchCode string
}

// ProcessCommitJob executes the idempotent chunked commit algorithm for a staged import job.
// Safe to invoke repeatedly after partial failures: rows with row_status='committed' are skipped.
func (s *Service) ProcessCommitJob(ctx context.Context, workspaceID, jobID uuid.UUID) (repository.ImportJob, error) {
	if err := s.ensureCommitDeps(); err != nil {
		return repository.ImportJob{}, err
	}

	var (
		job  repository.ImportJob
		rows []repository.ImportJobRow
	)
	if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		job, err = s.repo.GetJobByID(ctx, tx, workspaceID, jobID)
		if err != nil {
			return err
		}
		rows, err = s.repo.ListJobRows(ctx, tx, workspaceID, jobID)
		return err
	}); err != nil {
		return repository.ImportJob{}, err
	}

	switch job.Status {
	case domain.JobStatusCompleted, domain.JobStatusCompletedWithErrors:
		return job, nil
	case domain.JobStatusValidated, domain.JobStatusCommitting:
	default:
		return job, fmt.Errorf("%w: cannot process job in status %q", domain.ErrConflict, job.Status)
	}

	// Ensure started_at is stamped if called directly in tests while job.Status == validated.
	if job.StartedAt == nil {
		startNow := s.now().UTC()
		if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			var err error
			job, err = s.repo.MarkJobCommitting(ctx, tx, workspaceID, jobID, &startNow, startNow)
			return err
		}); err != nil {
			return repository.ImportJob{}, err
		}
	}

	principal := authdomain.Principal{
		Kind:   authdomain.PrincipalUser,
		UserID: job.CreatedByUserID,
	}

	locIDByLowerCode := make(map[string]uuid.UUID)
	var work []stagedCommitItem
	for _, r := range rows {
		if r.RowStatus == domain.RowStatusCommitted {
			if job.EntityKind == domain.EntityLocations && r.CommittedEntityID != nil && r.NaturalKey != nil {
				locIDByLowerCode[strings.ToLower(strings.TrimSpace(*r.NaturalKey))] = *r.CommittedEntityID
			}
			continue
		}
		if r.RowStatus != domain.RowStatusValid {
			continue
		}
		item := stagedCommitItem{row: r}
		if r.NaturalKey != nil {
			item.sortKey = strings.ToLower(*r.NaturalKey)
		}
		switch job.EntityKind {
		case domain.EntityLocations:
			var nl normalizedLocation
			if err := json.Unmarshal(r.NormalizedJSON, &nl); err == nil {
				item.locDepth = nl.Depth
			}
		case domain.EntityInitialStock:
			var nis normalizedInitialStock
			if err := json.Unmarshal(r.NormalizedJSON, &nis); err == nil {
				item.itemID = nis.ItemID
				item.locID = nis.LocationID
				if nis.BatchCode != nil {
					item.batchCode = *nis.BatchCode
				}
			}
		}
		work = append(work, item)
	}

	sortStagedCommitItems(job.EntityKind, work)

	if job.CommitPolicy == domain.PolicyAllOrNothing {
		return s.commitAllOrNothing(ctx, principal, workspaceID, job, work, locIDByLowerCode)
	}
	return s.commitValidOnlyChunks(ctx, principal, workspaceID, job, work, locIDByLowerCode)
}

func sortStagedCommitItems(entity domain.EntityKind, items []stagedCommitItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		switch entity {
		case domain.EntityLocations:
			if a.locDepth != b.locDepth {
				return a.locDepth < b.locDepth
			}
			return a.row.RowNumber < b.row.RowNumber
		case domain.EntityInitialStock:
			if cmp := strings.Compare(a.itemID.String(), b.itemID.String()); cmp != 0 {
				return cmp < 0
			}
			if cmp := strings.Compare(a.locID.String(), b.locID.String()); cmp != 0 {
				return cmp < 0
			}
			if a.batchCode != b.batchCode {
				return a.batchCode < b.batchCode
			}
			return a.row.RowNumber < b.row.RowNumber
		default:
			if a.sortKey != b.sortKey {
				return a.sortKey < b.sortKey
			}
			return a.row.RowNumber < b.row.RowNumber
		}
	})
}

func (s *Service) commitAllOrNothing(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	job repository.ImportJob,
	work []stagedCommitItem,
	locIDByLowerCode map[string]uuid.UUID,
) (repository.ImportJob, error) {
	now := s.now().UTC()
	var failedRowNum int

	txErr := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		defCtx, collector, owns := invapp.WithDeferredSyncChanges(ctx)
		updates := make([]repository.RowCommitUpdate, 0, len(work))
		for _, item := range work {
			entID, err := s.applySingleRowTx(defCtx, tx, principal, workspaceID, job, item.row, locIDByLowerCode)
			if err != nil {
				failedRowNum = item.row.RowNumber
				return err
			}
			updates = append(updates, repository.RowCommitUpdate{
				RowID:             item.row.ID,
				RowStatus:         domain.RowStatusCommitted,
				CommittedEntityID: &entID,
				ErrorsJSON:        json.RawMessage(`[]`),
			})
		}
		if owns {
			if _, err := invapp.FlushDeferredSyncChanges(defCtx, tx, s.repo, collector); err != nil {
				return fmt.Errorf("flush deferred sync changes: %w", err)
			}
		}
		return s.repo.MarkRowsCommitOutcome(ctx, tx, workspaceID, job.ID, updates, now)
	})

	finishNow := s.now().UTC()
	if txErr != nil {
		summary := txErr.Error()
		if failedRowNum > 0 {
			summary = fmt.Sprintf("row %d failed: %v", failedRowNum, txErr)
		}
		failedJob := s.markJobFailed(ctx, workspaceID, job.ID, principal.UserID, summary)
		return failedJob, txErr
	}

	var completed repository.ImportJob
	if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		counts, err := s.repo.CountRowStatuses(ctx, tx, workspaceID, job.ID)
		if err != nil {
			return err
		}
		completed, err = s.repo.CompleteJob(ctx, tx, workspaceID, job.ID, domain.JobStatusCompleted, counts.Committed, counts.Skipped, counts.Error, nil, nil, finishNow)
		if err != nil {
			return err
		}
		entID := completed.ID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &principal.UserID,
			EventType:   "import_job.completed",
			EntityType:  "import_job",
			EntityID:    &entID,
			Metadata:    map[string]any{"committedRows": counts.Committed, "entityKind": string(job.EntityKind)},
			OccurredAt:  finishNow,
		})
	}); err != nil {
		return repository.ImportJob{}, err
	}
	return completed, nil
}

func (s *Service) commitValidOnlyChunks(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	job repository.ImportJob,
	work []stagedCommitItem,
	locIDByLowerCode map[string]uuid.UUID,
) (repository.ImportJob, error) {
	for start := 0; start < len(work); start += domain.CommitChunkSize {
		end := min(start+domain.CommitChunkSize, len(work))
		chunk := work[start:end]
		chunkNow := s.now().UTC()
		chunkLocMap := cloneUUIDMap(locIDByLowerCode)

		err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
			if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
				return err
			}
			defCtx, collector, owns := invapp.WithDeferredSyncChanges(ctx)
			updates := make([]repository.RowCommitUpdate, 0, len(chunk))

			for _, item := range chunk {
				if _, err := tx.Exec(ctx, "SAVEPOINT imp_row"); err != nil {
					return fmt.Errorf("create row savepoint: %w", err)
				}
				spLen := collector.Len()

				entID, rowErr := s.applySingleRowTx(defCtx, tx, principal, workspaceID, job, item.row, chunkLocMap)
				if rowErr != nil {
					if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT imp_row"); rbErr != nil {
						return fmt.Errorf("rollback row savepoint: %w", rbErr)
					}
					if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT imp_row"); relErr != nil {
						return fmt.Errorf("release rolled-back row savepoint: %w", relErr)
					}
					collector.Truncate(spLen)

					errJSON, _ := json.Marshal([]string{rowErr.Error()})
					updates = append(updates, repository.RowCommitUpdate{
						RowID:      item.row.ID,
						RowStatus:  domain.RowStatusError,
						ErrorsJSON: errJSON,
					})
					continue
				}

				if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT imp_row"); err != nil {
					return fmt.Errorf("release row savepoint: %w", err)
				}
				updates = append(updates, repository.RowCommitUpdate{
					RowID:             item.row.ID,
					RowStatus:         domain.RowStatusCommitted,
					CommittedEntityID: &entID,
					ErrorsJSON:        json.RawMessage(`[]`),
				})
			}

			if owns {
				if _, err := invapp.FlushDeferredSyncChanges(defCtx, tx, s.repo, collector); err != nil {
					return fmt.Errorf("flush deferred sync changes: %w", err)
				}
			}
			return s.repo.MarkRowsCommitOutcome(ctx, tx, workspaceID, job.ID, updates, chunkNow)
		})
		if err != nil {
			failedJob := s.markJobFailed(ctx, workspaceID, job.ID, principal.UserID, err.Error())
			return failedJob, err
		}
		// Promote newly committed locations for subsequent chunks.
		locIDByLowerCode = chunkLocMap
	}

	// Recompute final counts and regenerate error_report.xlsx if any error rows exist (validation + commit-time).
	var (
		errRows []repository.ImportJobRow
		counts  repository.RowStatusCounts
	)
	if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		counts, err = s.repo.CountRowStatuses(ctx, tx, workspaceID, job.ID)
		if err != nil {
			return err
		}
		if counts.Error > 0 {
			errRows, err = s.repo.ListJobRowsByStatus(ctx, tx, workspaceID, job.ID, []domain.RowStatus{domain.RowStatusError})
			return err
		}
		return nil
	}); err != nil {
		return repository.ImportJob{}, err
	}

	var refreshedErrReportID *uuid.UUID
	if len(errRows) > 0 && s.mediaStore != nil && s.mediaStore.StorageAvailable() {
		var prev previewPayload
		_ = json.Unmarshal(job.PreviewJSON, &prev)
		if len(prev.Headers) > 0 {
			failedReport := make([]reader.FailedRow, 0, len(errRows))
			for _, er := range errRows {
				var vals map[string]string
				_ = json.Unmarshal(er.RawJSON, &vals)
				var errs []string
				_ = json.Unmarshal(er.ErrorsJSON, &errs)
				cells := make([]string, len(prev.Headers))
				for idx, h := range prev.Headers {
					cells[idx] = vals[h]
				}
				failedReport = append(failedReport, reader.FailedRow{
					RowNumber: er.RowNumber,
					RawCells:  cells,
					Errors:    errs,
				})
			}
			reportBytes, genErr := reader.GenerateErrorReportXLSX(prev.Headers, failedReport)
			if genErr != nil {
				failedJob := s.markJobFailed(ctx, workspaceID, job.ID, principal.UserID, fmt.Sprintf("generate commit error_report.xlsx: %v", genErr))
				return failedJob, fmt.Errorf("generate commit error_report.xlsx: %w", genErr)
			}
			asset, upErr := s.mediaStore.StoreServerAsset(ctx, workspaceID, principal.UserID, mediadomain.PurposeExportReport, excelContentType, reportBytes, "import_job.error_report_generated")
			if upErr != nil {
				failedJob := s.markJobFailed(ctx, workspaceID, job.ID, principal.UserID, fmt.Sprintf("upload commit error_report.xlsx: %v", upErr))
				return failedJob, fmt.Errorf("upload commit error_report.xlsx: %w", upErr)
			}
			refreshedErrReportID = &asset.ID
		}
	}

	finishNow := s.now().UTC()
	finalStatus := domain.JobStatusCompleted
	if counts.Error > 0 {
		finalStatus = domain.JobStatusCompletedWithErrors
	}
	var completed repository.ImportJob
	if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		completed, err = s.repo.CompleteJob(ctx, tx, workspaceID, job.ID, finalStatus, counts.Committed, counts.Skipped, counts.Error, refreshedErrReportID, nil, finishNow)
		if err != nil {
			return err
		}
		entID := completed.ID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &principal.UserID,
			EventType:   "import_job." + string(finalStatus),
			EntityType:  "import_job",
			EntityID:    &entID,
			Metadata: map[string]any{
				"committedRows": counts.Committed,
				"errorRows":     counts.Error,
				"skippedRows":   counts.Skipped,
				"entityKind":    string(job.EntityKind),
			},
			OccurredAt: finishNow,
		})
	}); err != nil {
		return repository.ImportJob{}, err
	}
	return completed, nil
}

func (s *Service) applySingleRowTx(
	ctx context.Context,
	tx db.DBTX,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	job repository.ImportJob,
	row repository.ImportJobRow,
	locIDByLowerCode map[string]uuid.UUID,
) (uuid.UUID, error) {
	switch job.EntityKind {
	case domain.EntityLocations:
		return s.applyLocationRowTx(ctx, tx, principal, workspaceID, row, locIDByLowerCode)
	case domain.EntitySuppliers:
		return s.applySupplierRowTx(ctx, tx, principal, workspaceID, row)
	case domain.EntityItems:
		return s.applyItemRowTx(ctx, tx, principal, workspaceID, row)
	case domain.EntityItemUOMs:
		return s.applyItemUOMRowTx(ctx, tx, principal, workspaceID, row)
	case domain.EntityRFIDTags:
		return s.applyRFIDTagRowTx(ctx, tx, principal, workspaceID, row)
	case domain.EntityInitialStock:
		return s.applyInitialStockRowTx(ctx, tx, principal, workspaceID, job.ID, row)
	default:
		return uuid.Nil, fmt.Errorf("%w: unsupported entityKind %q", domain.ErrValidation, job.EntityKind)
	}
}

func (s *Service) applyLocationRowTx(
	ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID,
	row repository.ImportJobRow, locIDByLowerCode map[string]uuid.UUID,
) (uuid.UUID, error) {
	var nl normalizedLocation
	if err := json.Unmarshal(row.NormalizedJSON, &nl); err != nil {
		return uuid.Nil, fmt.Errorf("unmarshal normalized location: %w", err)
	}
	parentID := nl.ParentID
	if parentID == nil && nl.ParentCode != nil {
		if resolved, ok := locIDByLowerCode[strings.ToLower(strings.TrimSpace(*nl.ParentCode))]; ok {
			id := resolved
			parentID = &id
		} else {
			return uuid.Nil, fmt.Errorf("parent location %q is unavailable because it failed to commit", *nl.ParentCode)
		}
	}

	if nl.ExistingID == nil {
		in := invapp.CreateLocationInput{
			ParentID:     parentID,
			Name:         derefStr(nl.Name),
			Code:         nl.Code,
			LocationType: invdomain.LocationType(derefStr(nl.LocationType)),
			QRToken:      nl.QRToken,
			RFIDEPC:      nl.RFIDEPC,
			MapX:         nl.MapX,
			MapY:         nl.MapY,
		}
		if nl.LocationRole != nil {
			lr := invdomain.LocationRole(*nl.LocationRole)
			in.LocationRole = &lr
		}
		if nl.Status != nil {
			st := invdomain.RecordStatus(*nl.Status)
			in.Status = &st
		}
		saved, _, err := s.locSvc.CreateTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return uuid.Nil, err
		}
		locIDByLowerCode[strings.ToLower(strings.TrimSpace(saved.Code))] = saved.ID
		return saved.ID, nil
	}

	ver, err := s.repo.ReadLocationVersion(ctx, tx, workspaceID, *nl.ExistingID)
	if err != nil {
		return uuid.Nil, err
	}
	in := invapp.UpdateLocationInput{ExpectedVersion: ver}
	changed := false
	if parentID != nil {
		in.ParentID = invdomain.Optional[uuid.UUID]{Set: true, Value: parentID}
		changed = true
	}
	if nl.Name != nil {
		in.Name = invdomain.Optional[string]{Set: true, Value: nl.Name}
		changed = true
	}
	if nl.LocationType != nil {
		lt := invdomain.LocationType(*nl.LocationType)
		in.LocationType = invdomain.Optional[invdomain.LocationType]{Set: true, Value: &lt}
		changed = true
	}
	if nl.LocationRole != nil {
		lr := invdomain.LocationRole(*nl.LocationRole)
		in.LocationRole = invdomain.Optional[invdomain.LocationRole]{Set: true, Value: &lr}
		changed = true
	}
	if nl.QRToken != nil {
		in.QRToken = invdomain.Optional[string]{Set: true, Value: nl.QRToken}
		changed = true
	}
	if nl.RFIDEPC != nil {
		in.RFIDEPC = invdomain.Optional[string]{Set: true, Value: nl.RFIDEPC}
		changed = true
	}
	if nl.MapX != nil {
		in.MapX = invdomain.Optional[string]{Set: true, Value: nl.MapX}
		changed = true
	}
	if nl.MapY != nil {
		in.MapY = invdomain.Optional[string]{Set: true, Value: nl.MapY}
		changed = true
	}
	if nl.Status != nil {
		st := invdomain.RecordStatus(*nl.Status)
		in.Status = invdomain.Optional[invdomain.RecordStatus]{Set: true, Value: &st}
		changed = true
	}
	if !changed {
		locIDByLowerCode[strings.ToLower(strings.TrimSpace(nl.Code))] = *nl.ExistingID
		return *nl.ExistingID, nil
	}
	saved, _, err := s.locSvc.UpdateTx(ctx, tx, principal, workspaceID, *nl.ExistingID, in)
	if err != nil {
		return uuid.Nil, err
	}
	locIDByLowerCode[strings.ToLower(strings.TrimSpace(saved.Code))] = saved.ID
	return saved.ID, nil
}

func (s *Service) applySupplierRowTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, row repository.ImportJobRow) (uuid.UUID, error) {
	var ns normalizedSupplier
	if err := json.Unmarshal(row.NormalizedJSON, &ns); err != nil {
		return uuid.Nil, fmt.Errorf("unmarshal normalized supplier: %w", err)
	}
	if ns.ExistingID == nil {
		in := invapp.CreateSupplierInput{
			Name:            ns.Name,
			PhoneCode:       ns.PhoneCode,
			Phone:           ns.Phone,
			Email:           ns.Email,
			AvgLeadTimeDays: ns.AvgLeadTimeDays,
			Notes:           ns.Notes,
		}
		if ns.Status != nil {
			st := invdomain.RecordStatus(*ns.Status)
			in.Status = &st
		}
		saved, _, err := s.supSvc.CreateTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return uuid.Nil, err
		}
		return saved.ID, nil
	}

	cur, err := s.repo.ReadSupplierForUpsert(ctx, tx, workspaceID, *ns.ExistingID)
	if err != nil {
		return uuid.Nil, err
	}
	in := invapp.UpdateSupplierInput{ExpectedVersion: cur.Version}
	hasChanges := false
	if ns.Name != "" && ns.Mapped["name"] && ns.Name != cur.Name {
		n := ns.Name
		in.Name = invdomain.Optional[string]{Set: true, Value: &n}
		hasChanges = true
	}
	if ns.PhoneCode != nil {
		in.PhoneCode = invdomain.Optional[string]{Set: true, Value: ns.PhoneCode}
		hasChanges = true
	}
	if ns.Phone != nil {
		in.Phone = invdomain.Optional[string]{Set: true, Value: ns.Phone}
		hasChanges = true
	}
	if ns.Email != nil {
		in.Email = invdomain.Optional[string]{Set: true, Value: ns.Email}
		hasChanges = true
	}
	if ns.AvgLeadTimeDays != nil {
		in.AvgLeadTimeDays = invdomain.Optional[int]{Set: true, Value: ns.AvgLeadTimeDays}
		hasChanges = true
	}
	if ns.Notes != nil {
		in.Notes = invdomain.Optional[string]{Set: true, Value: ns.Notes}
		hasChanges = true
	}
	if ns.Status != nil {
		st := invdomain.RecordStatus(*ns.Status)
		in.Status = invdomain.Optional[invdomain.RecordStatus]{Set: true, Value: &st}
		hasChanges = true
	}
	if !hasChanges {
		return cur.ID, nil
	}
	saved, _, err := s.supSvc.UpdateTx(ctx, tx, principal, workspaceID, *ns.ExistingID, in)
	if err != nil {
		return uuid.Nil, err
	}
	return saved.ID, nil
}

func (s *Service) applyItemRowTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, row repository.ImportJobRow) (uuid.UUID, error) {
	var ni normalizedItem
	if err := json.Unmarshal(row.NormalizedJSON, &ni); err != nil {
		return uuid.Nil, fmt.Errorf("unmarshal normalized item: %w", err)
	}
	if ni.ExistingID == nil {
		in := invapp.CreateItemInput{
			SKU:                 ni.SKU,
			Barcode:             ni.Barcode,
			QRToken:             ni.QRToken,
			Name:                derefStr(ni.Name),
			ItemKind:            invdomain.ItemKind(derefStr(ni.ItemKind)),
			Category:            derefStr(ni.Category),
			CustomAttributes:    ni.CustomAttributes,
			BaseUnit:            invdomain.BaseUnit(derefStr(ni.BaseUnit)),
			PackSizeNote:        ni.PackSizeNote,
			OrderingCost:        ni.OrderingCost,
			HoldingCostAnnual:   ni.HoldingCostAnnual,
			PreferredSupplierID: ni.PreferredSupplierID,
			DefaultLocationID:   ni.DefaultLocationID,
			MaintenanceNotes:    ni.MaintenanceNotes,
			NextMaintenanceDate: ni.NextMaintenanceDate,
			LastUnitCost:        ni.LastUnitCost,
			LastSalePrice:       ni.LastSalePrice,
			Currency:            ni.Currency,
			Notes:               ni.Notes,
		}
		if ni.MinStock != nil {
			in.MinStock = *ni.MinStock
		}
		if ni.ParLevel != nil {
			in.ParLevel = *ni.ParLevel
		} else {
			in.ParLevel = in.MinStock
		}
		if ni.SafetyStockDays != nil {
			in.SafetyStockDays = *ni.SafetyStockDays
		}
		if ni.AssetStatus != nil {
			as := invdomain.AssetStatus(*ni.AssetStatus)
			in.AssetStatus = &as
		}
		if ni.Status != nil {
			st := invdomain.RecordStatus(*ni.Status)
			in.Status = &st
		}
		saved, _, err := s.itemSvc.CreateTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return uuid.Nil, err
		}
		return saved.Item.ID, nil
	}

	ver, err := s.repo.ReadItemVersion(ctx, tx, workspaceID, *ni.ExistingID)
	if err != nil {
		return uuid.Nil, err
	}
	in := invapp.UpdateItemInput{ExpectedVersion: ver}
	if ni.SKU != nil {
		in.SKU = invdomain.Optional[string]{Set: true, Value: ni.SKU}
	}
	if ni.Barcode != nil {
		in.Barcode = invdomain.Optional[string]{Set: true, Value: ni.Barcode}
	}
	if ni.QRToken != nil {
		in.QRToken = invdomain.Optional[string]{Set: true, Value: ni.QRToken}
	}
	if ni.Name != nil {
		in.Name = invdomain.Optional[string]{Set: true, Value: ni.Name}
	}
	if ni.ItemKind != nil {
		ik := invdomain.ItemKind(*ni.ItemKind)
		in.ItemKind = invdomain.Optional[invdomain.ItemKind]{Set: true, Value: &ik}
	}
	if ni.Category != nil {
		in.Category = invdomain.Optional[string]{Set: true, Value: ni.Category}
	}
	if len(ni.CustomAttributes) > 0 {
		attrs := ni.CustomAttributes
		in.CustomAttributes = invdomain.Optional[map[string]any]{Set: true, Value: &attrs}
	}
	if ni.BaseUnit != nil {
		bu := invdomain.BaseUnit(*ni.BaseUnit)
		in.BaseUnit = invdomain.Optional[invdomain.BaseUnit]{Set: true, Value: &bu}
	}
	if ni.PackSizeNote != nil {
		in.PackSizeNote = invdomain.Optional[string]{Set: true, Value: ni.PackSizeNote}
	}
	if ni.MinStock != nil {
		in.MinStock = invdomain.Optional[int]{Set: true, Value: ni.MinStock}
	}
	if ni.ParLevel != nil {
		in.ParLevel = invdomain.Optional[int]{Set: true, Value: ni.ParLevel}
	}
	if ni.SafetyStockDays != nil {
		in.SafetyStockDays = invdomain.Optional[int]{Set: true, Value: ni.SafetyStockDays}
	}
	if ni.OrderingCost != nil {
		in.OrderingCost = invdomain.Optional[string]{Set: true, Value: ni.OrderingCost}
	}
	if ni.HoldingCostAnnual != nil {
		in.HoldingCostAnnual = invdomain.Optional[string]{Set: true, Value: ni.HoldingCostAnnual}
	}
	if ni.PreferredSupplierID != nil {
		in.PreferredSupplierID = invdomain.Optional[uuid.UUID]{Set: true, Value: ni.PreferredSupplierID}
	}
	if ni.DefaultLocationID != nil {
		in.DefaultLocationID = invdomain.Optional[uuid.UUID]{Set: true, Value: ni.DefaultLocationID}
	}
	if ni.AssetStatus != nil {
		as := invdomain.AssetStatus(*ni.AssetStatus)
		in.AssetStatus = invdomain.Optional[invdomain.AssetStatus]{Set: true, Value: &as}
	}
	if ni.MaintenanceNotes != nil {
		in.MaintenanceNotes = invdomain.Optional[string]{Set: true, Value: ni.MaintenanceNotes}
	}
	if ni.NextMaintenanceDate != nil {
		in.NextMaintenanceDate = invdomain.Optional[string]{Set: true, Value: ni.NextMaintenanceDate}
	}
	if ni.LastUnitCost != nil {
		in.LastUnitCost = invdomain.Optional[string]{Set: true, Value: ni.LastUnitCost}
	}
	if ni.LastSalePrice != nil {
		in.LastSalePrice = invdomain.Optional[string]{Set: true, Value: ni.LastSalePrice}
	}
	if ni.Currency != nil {
		in.Currency = invdomain.Optional[string]{Set: true, Value: ni.Currency}
	}
	if ni.Notes != nil {
		in.Notes = invdomain.Optional[string]{Set: true, Value: ni.Notes}
	}
	if ni.Status != nil {
		st := invdomain.RecordStatus(*ni.Status)
		in.Status = invdomain.Optional[invdomain.RecordStatus]{Set: true, Value: &st}
	}
	saved, _, err := s.itemSvc.UpdateTx(ctx, tx, principal, workspaceID, *ni.ExistingID, in)
	if err != nil {
		return uuid.Nil, err
	}
	return saved.Item.ID, nil
}

func (s *Service) applyItemUOMRowTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, row repository.ImportJobRow) (uuid.UUID, error) {
	var nu normalizedItemUOM
	if err := json.Unmarshal(row.NormalizedJSON, &nu); err != nil {
		return uuid.Nil, fmt.Errorf("unmarshal normalized item_uom: %w", err)
	}
	in := invapp.UpsertItemUOMInput{
		UOMCode:      nu.UOMCode,
		UOMLabel:     nu.UOMLabel,
		FactorToBase: nu.FactorToBase,
		Barcode:      nu.Barcode,
		UsageRole:    invdomain.UOMUsageRole(nu.UsageRole),
	}
	if nu.ExistingID != nil {
		cur, err := s.repo.ReadItemUOMForUpsert(ctx, tx, workspaceID, *nu.ExistingID)
		if err != nil {
			return uuid.Nil, err
		}
		id := cur.ID
		ver := cur.Version
		in.ID = &id
		in.ExpectedVersion = &ver
		if !nu.Mapped["barcode"] && nu.Barcode == nil {
			in.Barcode = cur.Barcode
		}
	}
	saved, _, err := s.itemSvc.UpsertItemUOMTx(ctx, tx, principal, workspaceID, nu.ItemID, in)
	if err != nil {
		return uuid.Nil, err
	}
	return saved.ID, nil
}

func (s *Service) applyRFIDTagRowTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, row repository.ImportJobRow) (uuid.UUID, error) {
	var nt normalizedRFIDTag
	if err := json.Unmarshal(row.NormalizedJSON, &nt); err != nil {
		return uuid.Nil, fmt.Errorf("unmarshal normalized rfid_tag: %w", err)
	}
	if nt.ExistingID == nil {
		in := rfidapp.CreateTagInput{
			EPC:        nt.EPC,
			TID:        nt.TID,
			TagType:    rfiddomain.TagType(derefStr(nt.TagType)),
			TargetType: rfiddomain.TargetType(derefStr(nt.TargetType)),
			ItemID:     nt.ItemID,
			ItemUOMID:  nt.ItemUOMID,
			BatchID:    nt.BatchID,
			LocationID: nt.LocationID,
		}
		if nt.Status != nil {
			st := rfiddomain.TagStatus(*nt.Status)
			in.Status = &st
		}
		saved, _, err := s.rfidSvc.CreateTx(ctx, tx, principal, workspaceID, in)
		if err != nil {
			return uuid.Nil, err
		}
		return saved.ID, nil
	}

	cur, err := s.repo.ReadRFIDTagForUpsert(ctx, tx, workspaceID, *nt.ExistingID)
	if err != nil {
		return uuid.Nil, err
	}
	in := rfidapp.UpdateTagInput{
		ExpectedVersion: cur.Version,
		TID:             nt.TID,
		ItemID:          nt.ItemID,
		ItemUOMID:       nt.ItemUOMID,
		BatchID:         nt.BatchID,
		LocationID:      nt.LocationID,
	}
	changed := nt.TID != nil || nt.ItemID != nil || nt.ItemUOMID != nil || nt.BatchID != nil || nt.LocationID != nil
	if nt.TagType != nil {
		tt := rfiddomain.TagType(*nt.TagType)
		in.TagType = &tt
		changed = true
	}
	effectiveTarget := rfiddomain.TargetType(cur.TargetType)
	if nt.TargetType != nil {
		tg := rfiddomain.TargetType(*nt.TargetType)
		in.TargetType = &tg
		effectiveTarget = tg
		changed = true
	}
	if nt.Status != nil {
		st := rfiddomain.TagStatus(*nt.Status)
		in.Status = &st
		changed = true
	}
	if !changed {
		return *nt.ExistingID, nil
	}
	// Clear incompatible foreign keys when target_type changes (enforcing ck_mag_rfid_target cleanly).
	if nt.TargetType != nil || nt.ItemID != nil || nt.ItemUOMID != nil || nt.BatchID != nil || nt.LocationID != nil {
		switch effectiveTarget {
		case rfiddomain.TargetItemUnit, rfiddomain.TargetReusableAsset:
			if nt.ItemUOMID == nil {
				in.ClearItemUOMID = true
			}
			if nt.BatchID == nil {
				in.ClearBatchID = true
			}
		case rfiddomain.TargetItemUOMPack:
			if nt.BatchID == nil {
				in.ClearBatchID = true
			}
		case rfiddomain.TargetBatch:
			if nt.ItemUOMID == nil {
				in.ClearItemUOMID = true
			}
		case rfiddomain.TargetLocation:
			if nt.ItemID == nil {
				in.ClearItemID = true
			}
			if nt.ItemUOMID == nil {
				in.ClearItemUOMID = true
			}
			if nt.BatchID == nil {
				in.ClearBatchID = true
			}
		}
	}
	saved, _, err := s.rfidSvc.UpdateTx(ctx, tx, principal, workspaceID, *nt.ExistingID, in)
	if err != nil {
		return uuid.Nil, err
	}
	return saved.ID, nil
}

func (s *Service) applyInitialStockRowTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID, jobID uuid.UUID, row repository.ImportJobRow) (uuid.UUID, error) {
	var nis normalizedInitialStock
	if err := json.Unmarshal(row.NormalizedJSON, &nis); err != nil {
		return uuid.Nil, fmt.Errorf("unmarshal normalized initial_stock: %w", err)
	}
	reason := "bulk_import:" + jobID.String() + ":row_" + strconv.Itoa(row.RowNumber)
	opID := row.RowOperationID
	res, _, err := s.movSvc.RecordTx(ctx, tx, principal, workspaceID, invapp.RecordMovementInput{
		ItemID:        nis.ItemID,
		LocationID:    nis.LocationID,
		MovementKind:  invdomain.MovementPurchaseIn,
		CaptureMethod: invdomain.CaptureMethodManual,
		QtyDelta:      nis.Qty,
		BatchCode:     nis.BatchCode,
		ExpiresAt:     nis.ExpiresAt,
		UnitCost:      nis.UnitCost,
		Currency:      nis.Currency,
		Reason:        &reason,
		OperationID:   &opID,
	}, false)
	if err != nil {
		return uuid.Nil, err
	}
	if len(res.Movements) == 0 {
		return uuid.Nil, errors.New("movement recorder returned no movement")
	}
	return res.Movements[0].ID, nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func cloneUUIDMap(m map[string]uuid.UUID) map[string]uuid.UUID {
	out := make(map[string]uuid.UUID, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
