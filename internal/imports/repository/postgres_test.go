package repository_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func seedImportPrereqs(t *testing.T, ctx context.Context, poolTxFn func(func(context.Context, db.DBTX) error) error, userID, wsID, otherWsID, mediaID, otherMediaID uuid.UUID) {
	t.Helper()
	err := poolTxFn(func(ctx context.Context, tx db.DBTX) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, email, full_name, password_hash, status)
			VALUES ($1, $2, 'Repo User', 'hash', 'active')
		`, userID, fmt.Sprintf("imp-repo-%s@example.test", userID)); err != nil {
			return err
		}
		for _, pair := range []struct {
			id   uuid.UUID
			name string
			tz   string
		}{
			{wsID, "ws-a-" + wsID.String(), "Europe/Madrid"},
			{otherWsID, "ws-b-" + otherWsID.String(), "UTC"},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
				VALUES ($1, $2, $3, 'EUR')
			`, pair.id, pair.name, pair.tz); err != nil {
				return err
			}
		}
		for _, m := range []struct {
			id   uuid.UUID
			wsID uuid.UUID
		}{
			{mediaID, wsID},
			{otherMediaID, otherWsID},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO magatzem.media_assets (
					id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, status, created_by_user_id, confirmed_at
				)
				VALUES ($1, $2, 'magatzem-media', $3, 'import_file', 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet', 1024, 'ready', $4, NOW())
			`, m.id, m.wsID, fmt.Sprintf("ws/%s/import/%s.xlsx", m.wsID, m.id), userID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seedImportPrereqs: %v", err)
	}
}

func TestImportJobRowsAndWorkerLifecycle(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 8)
	repo := repository.NewPostgresRepository()

	userID := mustV7(t)
	wsID := mustV7(t)
	otherWsID := mustV7(t)
	mediaID := mustV7(t)
	otherMediaID := mustV7(t)

	seedImportPrereqs(t, ctx, func(fn func(context.Context, db.DBTX) error) error {
		return db.WithTx(ctx, pool, fn)
	}, userID, wsID, otherWsID, mediaID, otherMediaID)

	now := time.Now().UTC().Truncate(time.Microsecond)
	jobID := mustV7(t)
	job := repository.ImportJob{
		ID:              jobID,
		WorkspaceID:     wsID,
		EntityKind:      domain.EntityItems,
		SourceMediaID:   mediaID,
		FileFormat:      domain.FormatXLSX,
		HeaderRow:       1,
		EncodingUsed:    "utf-8",
		ImportMode:      domain.ImportModeUpsert,
		CommitPolicy:    domain.PolicyValidOnly,
		DateFormat:      domain.DateFormatDMY,
		DecimalFormat:   domain.DecimalComma,
		MappingJSON:     json.RawMessage(`{"SKU":"sku","Nombre":"name"}`),
		PreviewJSON:     json.RawMessage(`{"headers":["SKU","Nombre"]}`),
		WarningsJSON:    json.RawMessage(`[]`),
		Status:          domain.JobStatusPreviewed,
		CreatedByUserID: userID,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		inserted, err := repo.InsertJob(ctx, tx, job)
		if err != nil {
			return err
		}
		if inserted.ID != jobID || inserted.Status != domain.JobStatusPreviewed {
			t.Fatalf("unexpected inserted job: %+v", inserted)
		}
		tz, err := repo.GetWorkspaceTimezone(ctx, tx, wsID)
		if err != nil || tz != "Europe/Madrid" {
			t.Fatalf("unexpected workspace timezone: %q err=%v", tz, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("insert job: %v", err)
	}

	// Workspace isolation must return ErrNotFound for otherWsID.
	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		_, err := repo.GetJobByID(ctx, tx, otherWsID, jobID)
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("expected ErrNotFound for cross-workspace GetJobByID, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("cross-workspace check: %v", err)
	}

	// Stage 1,100 rows (> 500 SendBatch chunk) and verify ordered retrieval & counts.
	const totalRows = 1100
	rows := make([]repository.ImportJobRow, totalRows)
	for i := 0; i < totalRows; i++ {
		nk := fmt.Sprintf("sku-%04d", i+1)
		status := domain.RowStatusValid
		errsJSON := json.RawMessage(`[]`)
		if i%100 == 0 {
			status = domain.RowStatusError
			errsJSON = json.RawMessage(`["missing barcode"]`)
		}
		rows[i] = repository.ImportJobRow{
			ID:             mustV7(t),
			WorkspaceID:    wsID,
			ImportJobID:    jobID,
			RowNumber:      i + 1,
			RowOperationID: mustV7(t),
			RowStatus:      status,
			NaturalKey:     &nk,
			RawJSON:        json.RawMessage(fmt.Sprintf(`{"SKU":"%s"}`, nk)),
			NormalizedJSON: json.RawMessage(fmt.Sprintf(`{"sku":"%s"}`, nk)),
			ErrorsJSON:     errsJSON,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	}

	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		if err := repo.ReplaceJobRows(ctx, tx, wsID, jobID, rows); err != nil {
			return err
		}
		_, err := repo.UpdateJobValidation(ctx, tx, wsID, jobID, repository.JobValidationUpdate{
			HeaderRow:     1,
			EncodingUsed:  "utf-8",
			ImportMode:    domain.ImportModeUpsert,
			CommitPolicy:  domain.PolicyValidOnly,
			DateFormat:    domain.DateFormatDMY,
			DecimalFormat: domain.DecimalComma,
			MappingJSON:   job.MappingJSON,
			WarningsJSON:  job.WarningsJSON,
			Status:        domain.JobStatusValidated,
			TotalRows:     totalRows,
			ValidRows:     totalRows - 11,
			ErrorRows:     11,
			UpdatedAt:     now.Add(time.Second),
		})
		return err
	}); err != nil {
		t.Fatalf("stage rows & validate: %v", err)
	}

	// Update a subset as committed inside TX, verify CountRowStatuses, ClaimNextCommittingJob & RecoverStuckCommittingJobs.
	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		validRows, err := repo.ListJobRowsByStatus(ctx, tx, wsID, jobID, []domain.RowStatus{domain.RowStatusValid})
		if err != nil {
			return err
		}
		if len(validRows) != totalRows-11 {
			t.Fatalf("expected %d valid rows, got %d", totalRows-11, len(validRows))
		}
		entID := mustV7(t)
		if err := repo.MarkRowsCommitOutcome(ctx, tx, wsID, jobID, []repository.RowCommitUpdate{
			{
				RowID:             validRows[0].ID,
				RowStatus:         domain.RowStatusCommitted,
				CommittedEntityID: &entID,
				ErrorsJSON:        json.RawMessage(`[]`),
			},
		}, now.Add(2*time.Second)); err != nil {
			return err
		}
		counts, err := repo.CountRowStatuses(ctx, tx, wsID, jobID)
		if err != nil {
			return err
		}
		if counts.Total != totalRows || counts.Committed != 1 || counts.Error != 11 || counts.Valid != totalRows-12 {
			t.Fatalf("unexpected row status counts: %+v", counts)
		}

		// Queue commit (started_at = nil), claim via SKIP LOCKED, recover stuck, then complete.
		if _, err := repo.MarkJobCommitting(ctx, tx, wsID, jobID, nil, now.Add(3*time.Second)); err != nil {
			return err
		}
		claimed, ok, err := repo.ClaimNextCommittingJob(ctx, tx, now.Add(4*time.Second))
		if err != nil || !ok || claimed.ID != jobID || claimed.StartedAt == nil {
			t.Fatalf("ClaimNextCommittingJob failed: ok=%v job=%+v err=%v", ok, claimed, err)
		}
		// Second claim while started_at is set returns ok=false.
		_, ok2, err := repo.ClaimNextCommittingJob(ctx, tx, now.Add(4*time.Second))
		if err != nil || ok2 {
			t.Fatalf("expected no second queued job, ok=%v err=%v", ok2, err)
		}
		recovered, err := repo.RecoverStuckCommittingJobs(ctx, tx, now.Add(5*time.Second))
		if err != nil || recovered != 1 {
			t.Fatalf("expected 1 recovered committing job, got %d err=%v", recovered, err)
		}
		completed, err := repo.CompleteJob(ctx, tx, wsID, jobID, domain.JobStatusCompletedWithErrors, 1, 0, 11, nil, nil, now.Add(6*time.Second))
		if err != nil || completed.Status != domain.JobStatusCompletedWithErrors || completed.CommittedRows != 1 {
			t.Fatalf("CompleteJob mismatch: %+v err=%v", completed, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("commit/worker lifecycle: %v", err)
	}
}

func TestMappingTemplatesAndBatchLookups(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 8)
	repo := repository.NewPostgresRepository()

	userID := mustV7(t)
	wsID := mustV7(t)
	otherWsID := mustV7(t)
	mediaID := mustV7(t)
	otherMediaID := mustV7(t)

	seedImportPrereqs(t, ctx, func(fn func(context.Context, db.DBTX) error) error {
		return db.WithTx(ctx, pool, fn)
	}, userID, wsID, otherWsID, mediaID, otherMediaID)

	now := time.Now().UTC().Truncate(time.Microsecond)
	locRootID, locChildID, locGrandID := mustV7(t), mustV7(t), mustV7(t)
	supID, itemID, uomID, batchID, tagID := mustV7(t), mustV7(t), mustV7(t), mustV7(t), mustV7(t)

	// Duplicate conflict check in its own TX (since unique violation aborts the TX).
	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		_, err := repo.InsertMappingTemplate(ctx, tx, repository.MappingTemplate{
			ID:              mustV7(t),
			WorkspaceID:     wsID,
			EntityKind:      domain.EntityItems,
			Name:            "ERP Export Standard",
			MappingJSON:     json.RawMessage(`{"Código":"sku","Nombre":"name"}`),
			OptionsJSON:     json.RawMessage(`{"delimiter":";"}`),
			CreatedByUserID: userID,
			CreatedAt:       now,
		})
		return err
	}); err != nil {
		t.Fatalf("insert mapping template: %v", err)
	}
	err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		_, dupErr := repo.InsertMappingTemplate(ctx, tx, repository.MappingTemplate{
			ID:              mustV7(t),
			WorkspaceID:     wsID,
			EntityKind:      domain.EntityItems,
			Name:            "  erp export standard ",
			MappingJSON:     json.RawMessage(`{}`),
			OptionsJSON:     json.RawMessage(`{}`),
			CreatedByUserID: userID,
			CreatedAt:       now,
		})
		return dupErr
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate template name, got %v", err)
	}

	// Seed operational entities and test mapping templates + all ANY($2) batch lookups.
	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		ek := domain.EntityItems
		list, err := repo.ListMappingTemplates(ctx, tx, wsID, &ek)
		if err != nil || len(list) != 1 {
			t.Fatalf("expected 1 template, got %d err=%v", len(list), err)
		}
		tplID := list[0].ID
		if err := repo.DeleteMappingTemplate(ctx, tx, otherWsID, tplID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("expected ErrNotFound deleting template across workspace, got %v", err)
		}
		if err := repo.DeleteMappingTemplate(ctx, tx, wsID, tplID); err != nil {
			return err
		}

		// Seed 3-level location tree, supplier, item, uom, quarantined batch, rfid tag.
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.locations (id, workspace_id, parent_id, name, code, location_type, location_role, qr_token, rfid_epc)
			VALUES
				($1, $4, NULL, 'Main Warehouse', 'WH-MAIN', 'warehouse', 'reserve', 'qr-wh', 'E2800001'),
				($2, $4, $1,   'Aisle A',        'AISLE-A', 'aisle',     'reserve', 'qr-aa', NULL),
				($3, $4, $2,   'Bin 01',         'BIN-01',  'bin',       'pick_face', 'qr-b1', NULL)
		`, locRootID, locChildID, locGrandID, wsID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.suppliers (id, workspace_id, name) VALUES ($1, $2, 'Distribuidora Iberia S.L.')
		`, supID, wsID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.items (id, workspace_id, sku, barcode, qr_token, template_item_code, name, item_kind, category, base_unit, default_location_id, currency, last_unit_cost)
			VALUES ($1, $2, 'GLV-NIT-M', '8412345678901', 'qr-glv', 'TPL-GLV', 'Guantes Nitrilo M', 'expirable_consumable', 'EPP', 'box', $3, 'EUR', 12.50)
		`, itemID, wsID, locGrandID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.item_uoms (id, workspace_id, item_id, uom_code, uom_label, factor_to_base, barcode, usage_role)
			VALUES ($1, $2, $3, 'CAJA10', 'Caja x 10', 10, '8412345678999', 'purchase')
		`, uomID, wsID, itemID); err != nil {
			return err
		}
		expDate := time.Date(2027, 6, 30, 0, 0, 0, 0, time.UTC)
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status, quarantine_reason)
			VALUES ($1, $2, $3, $4, 'LOT-Q1', $5, 0, 'quarantined', 'Humidity damaged')
		`, batchID, wsID, itemID, locGrandID, expDate); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tid, tag_type, target_type, item_id, status)
			VALUES ($1, $2, 'E2801160600002049A123456', 'E2003412', 'uhf', 'item_unit', $3, 'active')
		`, tagID, wsID, itemID); err != nil {
			return err
		}

		// Verify all batch lookups.
		locs, err := repo.LookupLocationsByKeys(ctx, tx, wsID, []string{"wh-main", "bin-01"}, nil, nil)
		if err != nil || len(locs) != 2 {
			t.Fatalf("LookupLocationsByKeys: len=%d err=%v", len(locs), err)
		}
		depths := map[string]int{}
		for _, l := range locs {
			depths[l.Code] = l.Depth
		}
		if depths["WH-MAIN"] != 1 || depths["BIN-01"] != 3 {
			t.Fatalf("unexpected location depths: %+v", depths)
		}

		sups, err := repo.LookupSuppliersByLowerNames(ctx, tx, wsID, []string{"distribuidora iberia s.l."})
		if err != nil || len(sups) != 1 || sups[0].ID != supID {
			t.Fatalf("LookupSuppliersByLowerNames: %+v err=%v", sups, err)
		}

		items, err := repo.LookupItemsByKeys(ctx, tx, wsID, []string{"glv-nit-m"}, nil, nil, nil)
		if err != nil || len(items) != 1 || items[0].ID != itemID {
			t.Fatalf("LookupItemsByKeys: %+v err=%v", items, err)
		}

		uoms, err := repo.LookupItemUOMs(ctx, tx, wsID, []uuid.UUID{itemID}, []string{"caja10"}, nil)
		if err != nil || len(uoms) != 1 || uoms[0].ID != uomID {
			t.Fatalf("LookupItemUOMs: %+v err=%v", uoms, err)
		}

		tags, err := repo.LookupRFIDTagsByEPCOrTID(ctx, tx, wsID, []string{"E2801160600002049A123456"}, nil)
		if err != nil || len(tags) != 1 || tags[0].ID != tagID {
			t.Fatalf("LookupRFIDTagsByEPCOrTID: %+v err=%v", tags, err)
		}

		batches, err := repo.LookupBatches(ctx, tx, wsID, []uuid.UUID{itemID}, []uuid.UUID{locGrandID}, []string{"LOT-Q1"})
		if err != nil || len(batches) != 1 || batches[0].ID != batchID || batches[0].Status != "quarantined" {
			t.Fatalf("LookupBatches: %+v err=%v", batches, err)
		}

		// Unlocked version / upsert readers.
		if v, err := repo.ReadLocationVersion(ctx, tx, wsID, locRootID); err != nil || v != 1 {
			t.Fatalf("ReadLocationVersion: v=%d err=%v", v, err)
		}
		if sState, err := repo.ReadSupplierForUpsert(ctx, tx, wsID, supID); err != nil || sState.Version != 1 || sState.Name == "" {
			t.Fatalf("ReadSupplierForUpsert: %+v err=%v", sState, err)
		}
		if v, err := repo.ReadItemVersion(ctx, tx, wsID, itemID); err != nil || v != 1 {
			t.Fatalf("ReadItemVersion: v=%d err=%v", v, err)
		}
		if uState, err := repo.ReadItemUOMForUpsert(ctx, tx, wsID, uomID); err != nil || uState.Version != 1 {
			t.Fatalf("ReadItemUOMForUpsert: %+v err=%v", uState, err)
		}
		if tState, err := repo.ReadRFIDTagForUpsert(ctx, tx, wsID, tagID); err != nil || tState.Version != 1 {
			t.Fatalf("ReadRFIDTagForUpsert: %+v err=%v", tState, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("templates & batch lookups: %v", err)
	}
}
