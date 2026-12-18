package db_test

import (
	"testing"
	"time"

	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func TestMigration0004IntegrityHardening(t *testing.T) {
	pool, ctx := openTestPool(t)

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	userID := mustUUIDv7(t)
	wsID := mustUUIDv7(t)
	loc1 := mustUUIDv7(t)
	loc2 := mustUUIDv7(t)
	item1 := mustUUIDv7(t)
	item2 := mustUUIDv7(t)
	uom1 := mustUUIDv7(t)
	uom2 := mustUUIDv7(t)
	batch1 := mustUUIDv7(t)
	batch2Loc2 := mustUUIDv7(t)
	batchItem2 := mustUUIDv7(t)

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, password_hash, full_name)
		VALUES ($1, 'harden@example.com', 'hash', 'Hardening Tester')
	`, userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name) VALUES ($1, 'WS Harden')`, wsID); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.locations (id, workspace_id, name, code, location_type, qr_token, rfid_epc)
		VALUES ($1, $2, 'Loc 1', 'L-01', 'bin', 'qr-l1', 'E280LOC001'),
		       ($3, $2, 'Loc 2', 'L-02', 'bin', 'qr-l2', NULL)
	`, loc1, wsID, loc2); err != nil {
		t.Fatalf("insert locations: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.items (id, workspace_id, qr_token, name, item_kind, category, base_unit)
		VALUES ($1, $2, 'qr-i1', 'Item 1', 'expirable_consumable', 'Cat', 'unit'),
		       ($3, $2, 'qr-i2', 'Item 2', 'expirable_consumable', 'Cat', 'unit')
	`, item1, wsID, item2); err != nil {
		t.Fatalf("insert items: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.item_uoms (id, workspace_id, item_id, uom_code, uom_label, factor_to_base, usage_role)
		VALUES ($1, $2, $3, 'BOX', 'Box 10', 10, 'purchase'),
		       ($4, $2, $5, 'BOX', 'Box 20', 20, 'purchase')
	`, uom1, wsID, item1, uom2, item2); err != nil {
		t.Fatalf("insert item_uoms: %v", err)
	}
	exp := time.Date(2027, 8, 1, 0, 0, 0, 0, time.UTC)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
		VALUES ($1, $2, $3, $4, 'B1', $5, 5, 'active'),
		       ($6, $2, $3, $7, 'B2', $5, 5, 'active'),
		       ($8, $2, $9, $4, 'B3', $5, 5, 'active')
	`, batch1, wsID, item1, loc1, exp, batch2Loc2, loc2, batchItem2, item2); err != nil {
		t.Fatalf("insert batches: %v", err)
	}

	// 1. rfid_tags rejects mismatched item_uom_id or batch_id belonging to item2.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_rfid_mismatch_uom", "23503", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, item_id, item_uom_id)
			VALUES ($1, $2, 'EPC-UOM-MISMATCH', 'uhf', 'item_uom_pack', $3, $4)
		`, mustUUIDv7(t), wsID, item1, uom2)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_rfid_mismatch_batch", "23503", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, item_id, batch_id)
			VALUES ($1, $2, 'EPC-BATCH-MISMATCH', 'uhf', 'batch', $3, $4)
		`, mustUUIDv7(t), wsID, item1, batchItem2)
		return err
	})

	// 2. inventory_movements rejects batch from wrong item_id or wrong location_id.
	now := time.Now().UTC()
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_wrong_batch_item", "23503", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, batch_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, $5, 'usage_out', -1, 5, 4, $6, $7)
		`, mustUUIDv7(t), wsID, item1, loc1, batchItem2, userID, now)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_wrong_batch_loc", "23503", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, batch_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, $5, 'usage_out', -1, 5, 4, $6, $7)
		`, mustUUIDv7(t), wsID, item1, loc1, batch2Loc2, userID, now)
		return err
	})

	// 3. inventory_movements rejects inverted signs and invalid transfer targets, and accepts valid transfer_out.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_out_pos", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, 'usage_out', 1, 5, 6, $5, $6)
		`, mustUUIDv7(t), wsID, item1, loc1, userID, now)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_in_neg", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, 'purchase_in', -1, 5, 4, $5, $6)
		`, mustUUIDv7(t), wsID, item1, loc1, userID, now)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_transfer_missing_target", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, 'transfer_out', -1, 5, 4, $5, $6)
		`, mustUUIDv7(t), wsID, item1, loc1, userID, now)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_transfer_self", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, target_location_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, $4, 'transfer_out', -1, 5, 4, $5, $6)
		`, mustUUIDv7(t), wsID, item1, loc1, userID, now)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_nontransfer_target", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, target_location_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, $5, 'purchase_in', 2, 5, 7, $6, $7)
		`, mustUUIDv7(t), wsID, item1, loc1, loc2, userID, now)
		return err
	})

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.inventory_movements
			(id, workspace_id, item_id, location_id, target_location_id, batch_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'transfer_out', -1, 5, 4, $7, $8)
	`, mustUUIDv7(t), wsID, item1, loc1, loc2, batch1, userID, now); err != nil {
		t.Fatalf("insert valid transfer_out: %v", err)
	}

	// 4. TRUNCATE on inventory_movements is blocked by trg_mag_inv_mov_no_truncate.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_truncate", "23001", func() error {
		_, err := tx.Exec(ctx, `TRUNCATE magatzem.inventory_movements`)
		return err
	})

	// 5. Batches require quarantine_reason when quarantined.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_batch_quar_null", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
			VALUES ($1, $2, $3, $4, 'Q1', $5, 2, 'quarantined')
		`, mustUUIDv7(t), wsID, item1, loc1, exp)
		return err
	})

	// 6. Locations reject self-parent and case-variant duplicate rfid_epc; item_uoms rejects case-variant duplicate uom_code.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_loc_self_parent", "23514", func() error {
		selfID := mustUUIDv7(t)
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.locations (id, workspace_id, parent_id, name, code, location_type, qr_token)
			VALUES ($1, $2, $1, 'Self', 'SELF', 'bin', 'qr-self')
		`, selfID, wsID)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_loc_dup_epc_case", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.locations (id, workspace_id, name, code, location_type, qr_token, rfid_epc)
			VALUES ($1, $2, 'Loc 3', 'L-03', 'bin', 'qr-l3', ' e280loc001 ')
		`, mustUUIDv7(t), wsID)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_uom_dup_case", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.item_uoms (id, workspace_id, item_id, uom_code, uom_label, factor_to_base, usage_role)
			VALUES ($1, $2, $3, ' box ', 'Box lower', 10, 'purchase')
		`, mustUUIDv7(t), wsID, item1)
		return err
	})

	// 7. external_scan_sessions enforces count bounds; external_scan_events normalizes EPC and checks timestamps.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_ess_counts", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.external_scan_sessions
				(id, workspace_id, source_app, reader_id, capture_method, direction, location_id, raw_tag_count, deduplicated_count, unknown_tag_count, status, operation_id, captured_at, processed_at)
			VALUES ($1, $2, 'handheld', 'rdr-1', 'rfid_uhf', 'out', $3, 2, 3, 0, 'processed', $4, $5, $5)
		`, mustUUIDv7(t), wsID, loc1, mustUUIDv7(t), now)
		return err
	})

	sessID := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.external_scan_sessions
			(id, workspace_id, source_app, reader_id, capture_method, direction, location_id, raw_tag_count, deduplicated_count, unknown_tag_count, status, operation_id, captured_at, processed_at)
		VALUES ($1, $2, 'handheld', 'rdr-1', 'rfid_uhf', 'out', $3, 4, 2, 1, 'partial_error', $4, $5, $5)
	`, sessID, wsID, loc1, mustUUIDv7(t), now); err != nil {
		t.Fatalf("insert external_scan_session: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.external_scan_events
			(id, workspace_id, session_id, epc, first_seen_at, last_seen_at, read_count, resolution)
		VALUES ($1, $2, $3, 'E280SCAN01', $4, $4, 2, 'unknown_tag')
	`, mustUUIDv7(t), wsID, sessID, now); err != nil {
		t.Fatalf("insert external_scan_event: %v", err)
	}
	expectSQLStateInSavepoint(t, ctx, tx, "sp_ese_dup_epc_case", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.external_scan_events
				(id, workspace_id, session_id, epc, first_seen_at, last_seen_at, read_count, resolution)
			VALUES ($1, $2, $3, ' e280scan01 ', $4, $4, 1, 'unknown_tag')
		`, mustUUIDv7(t), wsID, sessID, now)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_ese_bad_time", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.external_scan_events
				(id, workspace_id, session_id, epc, first_seen_at, last_seen_at, read_count, resolution)
			VALUES ($1, $2, $3, 'E280SCAN02', $4, $5, 1, 'unknown_tag')
		`, mustUUIDv7(t), wsID, sessID, now, now.Add(-time.Second))
		return err
	})

	// 8. Verify magatzem_runtime has SELECT, INSERT only on audit_events and sync_change_log.
	var roleExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'magatzem_runtime')`).Scan(&roleExists); err != nil {
		t.Fatalf("check role: %v", err)
	}
	if roleExists {
		for _, tbl := range []string{"magatzem.audit_events", "magatzem.sync_change_log"} {
			var canSel, canIns, canUpd, canDel, canTrunc bool
			if err := tx.QueryRow(ctx, `
				SELECT has_table_privilege('magatzem_runtime', $1, 'SELECT'),
				       has_table_privilege('magatzem_runtime', $1, 'INSERT'),
				       has_table_privilege('magatzem_runtime', $1, 'UPDATE'),
				       has_table_privilege('magatzem_runtime', $1, 'DELETE'),
				       has_table_privilege('magatzem_runtime', $1, 'TRUNCATE')
			`, tbl).Scan(&canSel, &canIns, &canUpd, &canDel, &canTrunc); err != nil {
				t.Fatalf("check privileges on %s: %v", tbl, err)
			}
			if !canSel || !canIns || canUpd || canDel || canTrunc {
				t.Fatalf("unexpected privileges on %s: select=%v insert=%v update=%v delete=%v truncate=%v",
					tbl, canSel, canIns, canUpd, canDel, canTrunc)
			}
		}
	}
}
