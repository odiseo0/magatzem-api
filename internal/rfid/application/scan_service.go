package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/rfid/domain"
	"github.com/odiseo0/magatzem-api/internal/rfid/repository"
)

// MovementRecorder invokes the inventory Kardex engine via a narrow application interface
// without importing internal/inventory/repository.
type MovementRecorder interface {
	RecordTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.RecordMovementInput, manageReceipt bool) (invdomain.RecordMovementResult, int64, error)
}

// IncidentCreator opens non-blocking unknown_rfid_tag incidents via a narrow application interface.
type IncidentCreator interface {
	CreateTx(ctx context.Context, tx db.DBTX, principal authdomain.Principal, workspaceID uuid.UUID, in invapp.CreateIncidentInput) (invdomain.Incident, int64, error)
}

// IngestScanSessionInput holds parameters for POST /v1/rfid/scan-sessions.
type IngestScanSessionInput struct {
	OperationID      uuid.UUID
	SourceApp        string
	ReaderID         string
	AntennaID        *string
	CaptureMethod    invdomain.CaptureMethod
	Direction        domain.ScanDirection
	LocationID       uuid.UUID
	TargetLocationID *uuid.UUID
	CapturedAt       *time.Time
	Reads            []domain.ScanReadInput
}

// ScanService ingests UHF/NFC burst scan sessions idempotently with deduplication,
// Kardex movement creation, and non-blocking unknown_rfid_tag incident recording.
type ScanService struct {
	pool       *pgxpool.Pool
	repo       *repository.PostgresRepository
	movements  MovementRecorder
	incidents  IncidentCreator
	audit      AuditRecorder
	authorizer WorkspaceAuthorizer
	now        func() time.Time
}

// NewScanService constructs an RFID ScanService.
func NewScanService(
	pool *pgxpool.Pool,
	repo *repository.PostgresRepository,
	movements MovementRecorder,
	incidents IncidentCreator,
	audit AuditRecorder,
	authorizer WorkspaceAuthorizer,
) *ScanService {
	return &ScanService{
		pool:       pool,
		repo:       repo,
		movements:  movements,
		incidents:  incidents,
		audit:      audit,
		authorizer: authorizer,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// WithClock overrides the service clock (intended for deterministic tests).
func (s *ScanService) WithClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

type itemTagWork struct {
	read domain.DeduplicatedRead
	info repository.ResolvedTagInfo
	qty  int
}

type storedScanReceipt struct {
	RequestHash string                   `json:"requestHash"`
	Result      domain.ScanSessionResult `json:"result"`
}

// IngestScanSession processes an RFID burst inside a single ACID transaction.
func (s *ScanService) IngestScanSession(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID uuid.UUID,
	in IngestScanSessionInput,
) (domain.ScanSessionResult, error) {
	if s.pool == nil || s.repo == nil || s.movements == nil || s.incidents == nil || s.audit == nil || s.authorizer == nil {
		return domain.ScanSessionResult{}, errors.New("rfid scan service is misconfigured: nil dependency")
	}
	if !domain.IsValidUUIDv7(workspaceID) {
		return domain.ScanSessionResult{}, fmt.Errorf("%w: workspaceId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(in.OperationID) {
		return domain.ScanSessionResult{}, fmt.Errorf("%w: operationId must be a valid UUIDv7", domain.ErrValidation)
	}
	if !domain.IsValidUUIDv7(in.LocationID) {
		return domain.ScanSessionResult{}, fmt.Errorf("%w: locationId must be a valid UUIDv7", domain.ErrValidation)
	}

	sourceApp, err := domain.SanitizeLabel(in.SourceApp, "sourceApp", domain.MaxSourceAppBytes)
	if err != nil {
		return domain.ScanSessionResult{}, err
	}
	readerID, err := domain.SanitizeLabel(in.ReaderID, "readerId", domain.MaxReaderIDBytes)
	if err != nil {
		return domain.ScanSessionResult{}, err
	}
	var antennaID *string
	if in.AntennaID != nil {
		ant, err := domain.SanitizeLabel(*in.AntennaID, "antennaId", domain.MaxAntennaIDBytes)
		if err != nil {
			return domain.ScanSessionResult{}, err
		}
		antennaID = &ant
	}
	if !in.Direction.Valid() {
		return domain.ScanSessionResult{}, fmt.Errorf("%w: unsupported direction %q", domain.ErrValidation, in.Direction)
	}
	if in.Direction == domain.DirectionTransfer {
		if in.TargetLocationID == nil || !domain.IsValidUUIDv7(*in.TargetLocationID) {
			return domain.ScanSessionResult{}, fmt.Errorf("%w: targetLocationId must be a valid UUIDv7 for transfer", domain.ErrValidation)
		}
		if *in.TargetLocationID == in.LocationID {
			return domain.ScanSessionResult{}, fmt.Errorf("%w: targetLocationId must differ from locationId", domain.ErrValidation)
		}
	} else if in.TargetLocationID != nil {
		return domain.ScanSessionResult{}, fmt.Errorf("%w: targetLocationId is only allowed when direction is transfer", domain.ErrValidation)
	}

	captureMethod := in.CaptureMethod
	if captureMethod == "" {
		captureMethod = invdomain.CaptureMethodRFIDUHF
	}
	if !captureMethod.Valid() || captureMethod == invdomain.CaptureMethodManual {
		return domain.ScanSessionResult{}, fmt.Errorf("%w: unsupported captureMethod %q", domain.ErrValidation, captureMethod)
	}

	now := s.now().UTC()
	capturedAt := now
	if in.CapturedAt != nil {
		if in.CapturedAt.IsZero() {
			return domain.ScanSessionResult{}, fmt.Errorf("%w: capturedAt must be non-zero", domain.ErrValidation)
		}
		capturedAt = in.CapturedAt.UTC()
	}

	deduped, err := domain.DeduplicateReads(in.Reads, capturedAt)
	if err != nil {
		return domain.ScanSessionResult{}, err
	}

	actorUserID, integrationTokenID, err := auditActor(principal, workspaceID)
	if err != nil {
		return domain.ScanSessionResult{}, err
	}

	reqHash, err := hashScanSessionInput(sourceApp, readerID, antennaID, captureMethod, in.Direction, in.LocationID, in.TargetLocationID, deduped)
	if err != nil {
		return domain.ScanSessionResult{}, fmt.Errorf("hash scan session: %w", err)
	}

	var result domain.ScanSessionResult
	err = db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, useOrRFIDIngestReq); err != nil {
			return err
		}

		if err := s.repo.LockOperationIdempotency(ctx, tx, workspaceID, in.OperationID); err != nil {
			return fmt.Errorf("lock operation idempotency: %w", err)
		}
		rec, recErr := s.repo.GetOperationReceipt(ctx, tx, workspaceID, in.OperationID)
		if recErr == nil {
			if rec.Action != "IngestRfidScanSession" || rec.Status != "applied" {
				return &domain.RuleError{Field: "operationId", Message: "operationId was already used for a different operation.", Unprocessable: true}
			}
			var stored storedScanReceipt
			if err := json.Unmarshal(rec.ResponseJSON, &stored); err != nil || stored.RequestHash != reqHash {
				return &domain.RuleError{Field: "operationId", Message: "operationId was already used with different scan session parameters.", Unprocessable: true}
			}
			stored.Result.IdempotentReplay = true
			result = stored.Result
			return nil
		}
		if !errors.Is(recErr, pgx.ErrNoRows) {
			return fmt.Errorf("check operation receipt: %w", recErr)
		}

		epcs := make([]string, len(deduped))
		for i, d := range deduped {
			epcs[i] = d.EPC
		}
		// Enforce global lock order: items (id ASC) -> locations (id ASC) -> rfid_tags (id ASC).
		// Retry via SAVEPOINT if a concurrent tag registration/rebind introduces a new item_id before rt FOR UPDATE.
		// Source: https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS
		tagItemIDs, err := s.repo.LookupTagItemIDsByEPCs(ctx, tx, workspaceID, epcs)
		if err != nil {
			return fmt.Errorf("lookup rfid tag item ids: %w", err)
		}
		lockedItemSet := make(map[uuid.UUID]struct{}, len(tagItemIDs))
		for _, id := range tagItemIDs {
			lockedItemSet[id] = struct{}{}
		}
		locIDs := []uuid.UUID{in.LocationID}
		if in.TargetLocationID != nil {
			locIDs = append(locIDs, *in.TargetLocationID)
		}

		var (
			locStatuses  map[uuid.UUID]string
			resolvedTags map[string]repository.ResolvedTagInfo
		)
		const maxLockAttempts = 3
		for attempt := 0; attempt < maxLockAttempts; attempt++ {
			if err := s.repo.LockItemsForShare(ctx, tx, workspaceID, tagItemIDs); err != nil {
				return fmt.Errorf("lock rfid tag items: %w", err)
			}
			if _, err := tx.Exec(ctx, "SAVEPOINT sp_rfid_lock"); err != nil {
				return fmt.Errorf("create rfid lock savepoint: %w", err)
			}
			locStatuses, err = s.repo.VerifyActiveLocations(ctx, tx, workspaceID, locIDs)
			if err != nil {
				return fmt.Errorf("verify scan locations: %w", err)
			}
			resolvedTags, err = s.repo.ResolveTagsByEPCs(ctx, tx, workspaceID, epcs)
			if err != nil {
				return fmt.Errorf("resolve rfid tags: %w", err)
			}
			var missingItems []uuid.UUID
			for _, info := range resolvedTags {
				if info.Tag.Status == domain.TagStatusActive && info.Tag.TargetType != domain.TargetLocation && info.Tag.ItemID != nil {
					if _, locked := lockedItemSet[*info.Tag.ItemID]; !locked {
						missingItems = append(missingItems, *info.Tag.ItemID)
					}
				}
			}
			if len(missingItems) == 0 || attempt == maxLockAttempts-1 {
				if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT sp_rfid_lock"); relErr != nil {
					return fmt.Errorf("release rfid lock savepoint: %w", relErr)
				}
				break
			}
			if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_rfid_lock"); rbErr != nil {
				return fmt.Errorf("rollback rfid lock savepoint: %w", rbErr)
			}
			if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT sp_rfid_lock"); relErr != nil {
				return fmt.Errorf("release rolled-back rfid lock savepoint: %w", relErr)
			}
			for _, id := range missingItems {
				if _, exists := lockedItemSet[id]; !exists {
					lockedItemSet[id] = struct{}{}
					tagItemIDs = append(tagItemIDs, id)
				}
			}
		}

		if status, ok := locStatuses[in.LocationID]; !ok {
			return domain.ErrNotFound
		} else if status != "active" {
			return &domain.RuleError{Field: "locationId", Message: "locationId is inactive.", Unprocessable: true}
		}
		if in.TargetLocationID != nil {
			if status, ok := locStatuses[*in.TargetLocationID]; !ok {
				return domain.ErrNotFound
			} else if status != "active" {
				return &domain.RuleError{Field: "targetLocationId", Message: "targetLocationId is inactive.", Unprocessable: true}
			}
		}

		sessionID, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate scan session id: %w", err)
		}

		if err := s.repo.InsertScanSession(ctx, tx, repository.ScanSessionRow{
			ID:                 sessionID,
			WorkspaceID:        workspaceID,
			SourceApp:          sourceApp,
			ReaderID:           readerID,
			AntennaID:          antennaID,
			CaptureMethod:      string(captureMethod),
			Direction:          in.Direction,
			LocationID:         in.LocationID,
			TargetLocationID:   in.TargetLocationID,
			RawTagCount:        len(in.Reads),
			DeduplicatedCount:  len(deduped),
			UnknownTagCount:    0,
			Status:             domain.ScanStatusReceived,
			IntegrationTokenID: integrationTokenID,
			OperationID:        in.OperationID,
			CapturedAt:         capturedAt,
			ProcessedAt:        now,
		}); err != nil {
			return err
		}

		txCtx, collector, ownSync := invapp.WithDeferredSyncChanges(ctx)

		type locTagWork struct {
			read domain.DeduplicatedRead
			tag  domain.RFIDTag
		}

		var (
			appliedCount     int
			unknownTagCount  int
			rejectedCount    int
			movementsCreated = []domain.ScanMovementCreated{}
			unknownTags      = []domain.UnknownTagIncident{}
			rejectedTags     = []domain.RejectedScanEvent{}
			locWork          []locTagWork
			itemWork         []itemTagWork
		)

		insertScanEv := func(row repository.ScanEventRow) error {
			evID, err := uuid.NewV7()
			if err != nil {
				return fmt.Errorf("generate scan event id: %w", err)
			}
			row.ID = evID
			return s.repo.InsertScanEvent(ctx, tx, row)
		}

		for _, read := range deduped {
			info, found := resolvedTags[read.EPC]
			if !found {
				unknownTagCount++
				epcCopy := read.EPC
				locCopy := in.LocationID
				sessCopy := sessionID
				note := fmt.Sprintf("Unregistered RFID EPC %s detected on reader %s.", read.EPC, readerID)
				inc, _, err := s.incidents.CreateTx(txCtx, tx, principal, workspaceID, invapp.CreateIncidentInput{
					IncidentType:  invdomain.IncidentUnknownRFIDTag,
					LocationID:    &locCopy,
					ScanSessionID: &sessCopy,
					UnknownEPC:    &epcCopy,
					Notes:         &note,
				})
				if err != nil {
					return fmt.Errorf("create unknown_rfid_tag incident: %w", err)
				}
				errCode := "UNKNOWN_RFID_TAG"
				if err := insertScanEv(repository.ScanEventRow{
					WorkspaceID: workspaceID,
					SessionID:   sessionID,
					EPC:         read.EPC,
					TID:         read.TID,
					RSSI:        read.RSSI,
					FirstSeenAt: read.FirstSeenAt,
					LastSeenAt:  read.LastSeenAt,
					ReadCount:   read.ReadCount,
					Resolution:  domain.EventResolutionUnknownTag,
					ErrorCode:   &errCode,
				}); err != nil {
					return fmt.Errorf("insert unknown scan event: %w", err)
				}
				unknownTags = append(unknownTags, domain.UnknownTagIncident{
					EPC:        read.EPC,
					IncidentID: inc.ID,
				})
				continue
			}

			tagIDCopy := info.Tag.ID
			if info.Tag.Status != domain.TagStatusActive {
				rejectedCount++
				errCode := "VALIDATION_ERROR"
				if err := insertScanEv(repository.ScanEventRow{
					WorkspaceID: workspaceID,
					SessionID:   sessionID,
					EPC:         read.EPC,
					TID:         read.TID,
					RFIDTagID:   &tagIDCopy,
					RSSI:        read.RSSI,
					FirstSeenAt: read.FirstSeenAt,
					LastSeenAt:  read.LastSeenAt,
					ReadCount:   read.ReadCount,
					Resolution:  domain.EventResolutionRejected,
					ErrorCode:   &errCode,
				}); err != nil {
					return fmt.Errorf("insert inactive tag scan event: %w", err)
				}
				rejectedTags = append(rejectedTags, domain.RejectedScanEvent{
					EPC:       read.EPC,
					ErrorCode: errCode,
					Message:   fmt.Sprintf("RFID tag is %s and not active.", info.Tag.Status),
				})
				continue
			}

			if info.Tag.TargetType == domain.TargetLocation {
				locWork = append(locWork, locTagWork{read: read, tag: info.Tag})
				continue
			}

			if info.Tag.ItemID == nil || info.ItemStatus == nil || *info.ItemStatus != "active" {
				rejectedCount++
				errCode := "VALIDATION_ERROR"
				if err := insertScanEv(repository.ScanEventRow{
					WorkspaceID: workspaceID,
					SessionID:   sessionID,
					EPC:         read.EPC,
					TID:         read.TID,
					RFIDTagID:   &tagIDCopy,
					RSSI:        read.RSSI,
					FirstSeenAt: read.FirstSeenAt,
					LastSeenAt:  read.LastSeenAt,
					ReadCount:   read.ReadCount,
					Resolution:  domain.EventResolutionRejected,
					ErrorCode:   &errCode,
				}); err != nil {
					return fmt.Errorf("insert inactive item scan event: %w", err)
				}
				rejectedTags = append(rejectedTags, domain.RejectedScanEvent{
					EPC:       read.EPC,
					ErrorCode: errCode,
					Message:   "Linked item is inactive or missing.",
				})
				continue
			}

			qty := 1
			if info.Tag.TargetType == domain.TargetItemUOMPack && info.FactorToBase != nil && *info.FactorToBase > 0 {
				qty = *info.FactorToBase
			}
			itemWork = append(itemWork, itemTagWork{read: read, info: info, qty: qty})
		}

		// Update location tags in ascending tag ID order (already locked FOR UPDATE OF rt).
		slices.SortFunc(locWork, func(a, b locTagWork) int {
			return bytes.Compare(a.tag.ID[:], b.tag.ID[:])
		})
		for _, lw := range locWork {
			if err := s.repo.UpdateTagLastSeen(ctx, tx, workspaceID, lw.tag.ID, lw.read.LastSeenAt); err != nil {
				return fmt.Errorf("update location tag last_seen_at: %w", err)
			}
			tagIDCopy := lw.tag.ID
			if err := insertScanEv(repository.ScanEventRow{
				WorkspaceID: workspaceID,
				SessionID:   sessionID,
				EPC:         lw.read.EPC,
				TID:         lw.read.TID,
				RFIDTagID:   &tagIDCopy,
				RSSI:        lw.read.RSSI,
				FirstSeenAt: lw.read.FirstSeenAt,
				LastSeenAt:  lw.read.LastSeenAt,
				ReadCount:   lw.read.ReadCount,
				Resolution:  domain.EventResolutionApplied,
			}); err != nil {
				return fmt.Errorf("insert location scan event: %w", err)
			}
			appliedCount++
		}

		// Deterministic order (item_id ASC, tag_id ASC) prevents lock-order deadlocks.
		slices.SortFunc(itemWork, func(a, b itemTagWork) int {
			if c := bytes.Compare((*a.info.Tag.ItemID)[:], (*b.info.Tag.ItemID)[:]); c != 0 {
				return c
			}
			return bytes.Compare(a.info.Tag.ID[:], b.info.Tag.ID[:])
		})

		if in.Direction == domain.DirectionCycleCount {
			// Group reads by item_id at locationId and compute delta against live stock_balances.
			var idx int
			for idx < len(itemWork) {
				itemID := *itemWork[idx].info.Tag.ItemID
				end := idx + 1
				scannedQty := itemWork[idx].qty
				for end < len(itemWork) && *itemWork[end].info.Tag.ItemID == itemID {
					scannedQty += itemWork[end].qty
					end++
				}
				group := itemWork[idx:end]
				idx = end

				currentQty, err := s.repo.GetStockBalanceQty(ctx, tx, workspaceID, itemID, in.LocationID, now)
				if err != nil {
					return fmt.Errorf("read stock balance for rfid cycle count: %w", err)
				}
				delta := scannedQty - currentQty

				if delta == 0 {
					for _, w := range group {
						if err := s.repo.UpdateTagLastSeen(ctx, tx, workspaceID, w.info.Tag.ID, w.read.LastSeenAt); err != nil {
							return fmt.Errorf("update tag last_seen_at: %w", err)
						}
						tagIDCopy := w.info.Tag.ID
						if err := insertScanEv(repository.ScanEventRow{
							WorkspaceID: workspaceID,
							SessionID:   sessionID,
							EPC:         w.read.EPC,
							TID:         w.read.TID,
							RFIDTagID:   &tagIDCopy,
							RSSI:        w.read.RSSI,
							FirstSeenAt: w.read.FirstSeenAt,
							LastSeenAt:  w.read.LastSeenAt,
							ReadCount:   w.read.ReadCount,
							Resolution:  domain.EventResolutionApplied,
						}); err != nil {
							return fmt.Errorf("insert unchanged cycle count scan event: %w", err)
						}
						appliedCount++
					}
					continue
				}

				savedLen := collector.Len()
				if _, err := tx.Exec(ctx, "SAVEPOINT sp_rfid_cc"); err != nil {
					return fmt.Errorf("create cycle count savepoint: %w", err)
				}
				sessCopy := sessionID
				opCopy := in.OperationID
				var rfidTagPtr, batchIDPtr *uuid.UUID
				if commonBatch := commonGroupBatchID(group); commonBatch != nil {
					batchIDPtr = commonBatch
					firstTagID := group[0].info.Tag.ID
					rfidTagPtr = &firstTagID
				} else if !hasBatchTag(group) {
					firstTagID := group[0].info.Tag.ID
					rfidTagPtr = &firstTagID
				}
				reason := fmt.Sprintf("RFID cycle count scan (%s)", readerID)
				movRes, _, movErr := s.movements.RecordTx(txCtx, tx, principal, workspaceID, invapp.RecordMovementInput{
					ItemID:        itemID,
					LocationID:    in.LocationID,
					MovementKind:  invdomain.MovementCycleCountAdjustment,
					CaptureMethod: captureMethod,
					QtyDelta:      delta,
					BatchID:       batchIDPtr,
					RFIDTagID:     rfidTagPtr,
					ScanSessionID: &sessCopy,
					OperationID:   &opCopy,
					Reason:        &reason,
					OccurredAt:    &capturedAt,
				}, false)
				if movErr != nil {
					code, msg, businessErr := classifyRFIDMovementError(movErr)
					if !businessErr {
						return movErr
					}
					if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_rfid_cc"); rbErr != nil {
						return fmt.Errorf("rollback cycle count savepoint: %w", rbErr)
					}
					if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT sp_rfid_cc"); relErr != nil {
						return fmt.Errorf("release cycle count savepoint: %w", relErr)
					}
					collector.Truncate(savedLen)
					for _, w := range group {
						rejectedCount++
						tagIDCopy := w.info.Tag.ID
						if err := insertScanEv(repository.ScanEventRow{
							WorkspaceID: workspaceID,
							SessionID:   sessionID,
							EPC:         w.read.EPC,
							TID:         w.read.TID,
							RFIDTagID:   &tagIDCopy,
							RSSI:        w.read.RSSI,
							FirstSeenAt: w.read.FirstSeenAt,
							LastSeenAt:  w.read.LastSeenAt,
							ReadCount:   w.read.ReadCount,
							Resolution:  domain.EventResolutionRejected,
							ErrorCode:   &code,
						}); err != nil {
							return fmt.Errorf("insert rejected cycle count scan event: %w", err)
						}
						rejectedTags = append(rejectedTags, domain.RejectedScanEvent{
							EPC:       w.read.EPC,
							ErrorCode: code,
							Message:   msg,
						})
					}
					continue
				}
				if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT sp_rfid_cc"); err != nil {
					return fmt.Errorf("release cycle count savepoint: %w", err)
				}
				for _, m := range movRes.Movements {
					movementsCreated = append(movementsCreated, domain.ScanMovementCreated{
						MovementID: m.ID,
						ItemID:     m.ItemID,
						RFIDTagID:  m.RFIDTagID,
						QtyDelta:   m.QtyDelta,
					})
				}
				for _, w := range group {
					if err := s.repo.UpdateTagLastSeen(ctx, tx, workspaceID, w.info.Tag.ID, w.read.LastSeenAt); err != nil {
						return fmt.Errorf("update tag last_seen_at: %w", err)
					}
					tagIDCopy := w.info.Tag.ID
					if err := insertScanEv(repository.ScanEventRow{
						WorkspaceID: workspaceID,
						SessionID:   sessionID,
						EPC:         w.read.EPC,
						TID:         w.read.TID,
						RFIDTagID:   &tagIDCopy,
						RSSI:        w.read.RSSI,
						FirstSeenAt: w.read.FirstSeenAt,
						LastSeenAt:  w.read.LastSeenAt,
						ReadCount:   w.read.ReadCount,
						Resolution:  domain.EventResolutionApplied,
					}); err != nil {
						return fmt.Errorf("insert applied cycle count scan event: %w", err)
					}
					appliedCount++
				}
			}
		} else {
			for _, w := range itemWork {
				var kind invdomain.MovementKind
				var qtyDelta int
				switch in.Direction {
				case domain.DirectionIn:
					kind = invdomain.MovementPurchaseIn
					qtyDelta = w.qty
				case domain.DirectionOut:
					kind = invdomain.MovementUsageOut
					qtyDelta = -w.qty
				case domain.DirectionTransfer:
					kind = invdomain.MovementTransferOut
					qtyDelta = -w.qty
				}

				savedLen := collector.Len()
				if _, err := tx.Exec(ctx, "SAVEPOINT sp_rfid_ev"); err != nil {
					return fmt.Errorf("create rfid event savepoint: %w", err)
				}
				tagIDCopy := w.info.Tag.ID
				sessCopy := sessionID
				opCopy := in.OperationID
				movRes, _, movErr := s.movements.RecordTx(txCtx, tx, principal, workspaceID, invapp.RecordMovementInput{
					ItemID:           *w.info.Tag.ItemID,
					LocationID:       in.LocationID,
					TargetLocationID: in.TargetLocationID,
					MovementKind:     kind,
					CaptureMethod:    captureMethod,
					QtyDelta:         qtyDelta,
					BatchID:          w.info.Tag.BatchID,
					RFIDTagID:        &tagIDCopy,
					ScanSessionID:    &sessCopy,
					OperationID:      &opCopy,
					OccurredAt:       &capturedAt,
				}, false)
				if movErr != nil {
					code, msg, businessErr := classifyRFIDMovementError(movErr)
					if !businessErr {
						return movErr
					}
					if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_rfid_ev"); rbErr != nil {
						return fmt.Errorf("rollback rfid event savepoint: %w", rbErr)
					}
					if _, relErr := tx.Exec(ctx, "RELEASE SAVEPOINT sp_rfid_ev"); relErr != nil {
						return fmt.Errorf("release rfid event savepoint: %w", relErr)
					}
					collector.Truncate(savedLen)
					rejectedCount++
					if err := insertScanEv(repository.ScanEventRow{
						WorkspaceID: workspaceID,
						SessionID:   sessionID,
						EPC:         w.read.EPC,
						TID:         w.read.TID,
						RFIDTagID:   &tagIDCopy,
						RSSI:        w.read.RSSI,
						FirstSeenAt: w.read.FirstSeenAt,
						LastSeenAt:  w.read.LastSeenAt,
						ReadCount:   w.read.ReadCount,
						Resolution:  domain.EventResolutionRejected,
						ErrorCode:   &code,
					}); err != nil {
						return fmt.Errorf("insert rejected rfid scan event: %w", err)
					}
					rejectedTags = append(rejectedTags, domain.RejectedScanEvent{
						EPC:       w.read.EPC,
						ErrorCode: code,
						Message:   msg,
					})
					continue
				}
				if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT sp_rfid_ev"); err != nil {
					return fmt.Errorf("release rfid event savepoint: %w", err)
				}

				if err := s.repo.UpdateTagLastSeen(ctx, tx, workspaceID, w.info.Tag.ID, w.read.LastSeenAt); err != nil {
					return fmt.Errorf("update rfid tag last_seen_at: %w", err)
				}
				if err := insertScanEv(repository.ScanEventRow{
					WorkspaceID: workspaceID,
					SessionID:   sessionID,
					EPC:         w.read.EPC,
					TID:         w.read.TID,
					RFIDTagID:   &tagIDCopy,
					RSSI:        w.read.RSSI,
					FirstSeenAt: w.read.FirstSeenAt,
					LastSeenAt:  w.read.LastSeenAt,
					ReadCount:   w.read.ReadCount,
					Resolution:  domain.EventResolutionApplied,
				}); err != nil {
					return fmt.Errorf("insert applied rfid scan event: %w", err)
				}
				appliedCount++
				for _, m := range movRes.Movements {
					// Record transfer_out (or primary) movement summary cleanly.
					if in.Direction == domain.DirectionTransfer && m.MovementKind == invdomain.MovementTransferIn {
						continue
					}
					movementsCreated = append(movementsCreated, domain.ScanMovementCreated{
						MovementID: m.ID,
						ItemID:     m.ItemID,
						RFIDTagID:  m.RFIDTagID,
						QtyDelta:   m.QtyDelta,
					})
				}
			}
		}

		finalStatus := domain.ScanStatusProcessed
		if unknownTagCount > 0 || rejectedCount > 0 {
			finalStatus = domain.ScanStatusPartialError
		}
		if err := s.repo.UpdateScanSessionOutcome(ctx, tx, workspaceID, sessionID, unknownTagCount, finalStatus, now); err != nil {
			return fmt.Errorf("finalize scan session: %w", err)
		}

		result = domain.ScanSessionResult{
			SessionID:         sessionID,
			Status:            finalStatus,
			RawTagCount:       len(in.Reads),
			DeduplicatedCount: len(deduped),
			AppliedCount:      appliedCount,
			UnknownTagCount:   unknownTagCount,
			RejectedCount:     rejectedCount,
			MovementsCreated:  movementsCreated,
			UnknownTags:       unknownTags,
			RejectedTags:      rejectedTags,
		}

		sessEntityID := sessionID
		if err := s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID:        workspaceID,
			ActorUserID:        actorUserID,
			IntegrationTokenID: integrationTokenID,
			EventType:          "rfid.scan_session_ingested",
			EntityType:         "external_scan_session",
			EntityID:           &sessEntityID,
			Metadata: map[string]any{
				"direction":         string(in.Direction),
				"status":            string(finalStatus),
				"rawTagCount":       result.RawTagCount,
				"deduplicatedCount": result.DeduplicatedCount,
				"appliedCount":      result.AppliedCount,
				"unknownTagCount":   result.UnknownTagCount,
				"rejectedCount":     result.RejectedCount,
			},
			OccurredAt: now,
		}); err != nil {
			return fmt.Errorf("record audit event: %w", err)
		}

		if ownSync {
			if _, err := invapp.FlushDeferredSyncChanges(ctx, tx, s.repo, collector); err != nil {
				return fmt.Errorf("flush rfid scan sync changes: %w", err)
			}
		}

		receiptBytes, err := json.Marshal(storedScanReceipt{
			RequestHash: reqHash,
			Result:      result,
		})
		if err != nil {
			return fmt.Errorf("marshal scan session receipt: %w", err)
		}
		if err := s.repo.InsertOperationReceipt(ctx, tx, workspaceID, in.OperationID, "IngestRfidScanSession", "applied", nil, receiptBytes, now); err != nil {
			return fmt.Errorf("insert scan session receipt: %w", err)
		}
		return nil
	})
	if err != nil {
		return domain.ScanSessionResult{}, err
	}
	return result, nil
}

func commonGroupBatchID(group []itemTagWork) *uuid.UUID {
	if len(group) == 0 || group[0].info.Tag.BatchID == nil {
		return nil
	}
	first := *group[0].info.Tag.BatchID
	for _, w := range group[1:] {
		if w.info.Tag.BatchID == nil || *w.info.Tag.BatchID != first {
			return nil
		}
	}
	return &first
}

func hasBatchTag(group []itemTagWork) bool {
	for _, w := range group {
		if w.info.Tag.BatchID != nil || w.info.Tag.TargetType == domain.TargetBatch {
			return true
		}
	}
	return false
}

func classifyRFIDMovementError(err error) (string, string, bool) {
	var stockErr *invdomain.InsufficientStockError
	if errors.As(err, &stockErr) {
		return "INSUFFICIENT_STOCK", "Insufficient stock available.", true
	}
	var ruleErr *invdomain.RuleError
	if errors.As(err, &ruleErr) {
		return "VALIDATION_ERROR", ruleErr.Message, true
	}
	switch {
	case errors.Is(err, invdomain.ErrBatchRequiredPositiveAdjustment):
		return "BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT", "Batch and expiration date are required for positive adjustment on expirable items.", true
	case errors.Is(err, invdomain.ErrExpiredBatchBlocked):
		return "EXPIRED_BATCH_BLOCKED", "Expired batch cannot be consumed.", true
	case errors.Is(err, invdomain.ErrQuarantinedBatchBlocked):
		return "QUARANTINED_BATCH_BLOCKED", "Quarantined batch cannot be consumed.", true
	case errors.Is(err, invdomain.ErrNotFound):
		return "NOT_FOUND", "Referenced batch or item was not found at location.", true
	case errors.Is(err, invdomain.ErrValidation):
		return "VALIDATION_ERROR", err.Error(), true
	default:
		return "", "", false
	}
}

func hashScanSessionInput(
	sourceApp, readerID string,
	antennaID *string,
	captureMethod invdomain.CaptureMethod,
	direction domain.ScanDirection,
	locationID uuid.UUID,
	targetLocationID *uuid.UUID,
	deduped []domain.DeduplicatedRead,
) (string, error) {
	epcs := make([]string, len(deduped))
	for i, d := range deduped {
		epcs[i] = fmt.Sprintf("%s#%d", d.EPC, d.ReadCount)
	}
	raw, err := json.Marshal(struct {
		SourceApp        string                  `json:"sourceApp"`
		ReaderID         string                  `json:"readerId"`
		AntennaID        *string                 `json:"antennaId,omitempty"`
		CaptureMethod    invdomain.CaptureMethod `json:"captureMethod"`
		Direction        domain.ScanDirection    `json:"direction"`
		LocationID       uuid.UUID               `json:"locationId"`
		TargetLocationID *uuid.UUID              `json:"targetLocationId,omitempty"`
		EPCs             []string                `json:"epcs"`
	}{
		SourceApp:        sourceApp,
		ReaderID:         readerID,
		AntennaID:        antennaID,
		CaptureMethod:    captureMethod,
		Direction:        direction,
		LocationID:       locationID,
		TargetLocationID: targetLocationID,
		EPCs:             epcs,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
