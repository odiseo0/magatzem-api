package db_test

import (
	"testing"
	"time"

	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func TestMigration0007Phase2KardexAndSyncHardening(t *testing.T) {
	pool, ctx := openTestPool(t)

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	// Re-applying migrations must remain strictly idempotent.
	appliedAgain, err := db.Migrate(ctx, pool, migrations.FS)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if len(appliedAgain) != 0 {
		t.Fatalf("expected 0 migrations on second Migrate, got %v", appliedAgain)
	}

	var count0007 int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM magatzem.schema_migrations WHERE version = '0007_phase2_kardex_sync_hardening.sql'`).Scan(&count0007); err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	if count0007 != 1 {
		t.Fatalf("expected 0007 recorded once, got %d", count0007)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	wsID := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	locID := mustUUIDv7(t)
	itemID := mustUUIDv7(t)
	tag1 := mustUUIDv7(t)
	tag2 := mustUUIDv7(t)
	opID := mustUUIDv7(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES ($1, 'https://auth.test/', 'sub-mig0007', 'mig0007@magatzem.test', NULL, 'Mig 0007', 'active')
	`, userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Mig0007 WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.locations (id, workspace_id, name, code, location_type, location_role, qr_token)
		VALUES ($1, $2, 'Rack 1', 'R1', 'rack', 'pick_face', 'loc_r1')
	`, locID, wsID); err != nil {
		t.Fatalf("seed location: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.items (id, workspace_id, qr_token, name, item_kind, category, base_unit)
		VALUES ($1, $2, 'itm_0007', 'Cable', 'consumable', 'Cables', 'unit')
	`, itemID, wsID); err != nil {
		t.Fatalf("seed item: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, item_id, status)
		VALUES
			($1, $3, 'E280MIG0007TAG1', 'uhf', 'item_unit', $4, 'active'),
			($2, $3, 'E280MIG0007TAG2', 'uhf', 'item_unit', $4, 'active')
	`, tag1, tag2, wsID, itemID); err != nil {
		t.Fatalf("seed rfid_tags: %v", err)
	}

	// 1. Two movements with identical (operation_id, item_id, location_id, movement_kind) and distinct rfid_tag_id succeed.
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.inventory_movements
			(id, workspace_id, item_id, location_id, rfid_tag_id, movement_kind, capture_method, qty_delta, qty_before, qty_after, actor_user_id, operation_id, occurred_at)
		VALUES
			($1, $3, $4, $5, $6, 'purchase_in', 'rfid_uhf', 1, 0, 1, $8, $9, $10),
			($2, $3, $4, $5, $7, 'purchase_in', 'rfid_uhf', 1, 1, 2, $8, $9, $10)
	`, mustUUIDv7(t), mustUUIDv7(t), wsID, itemID, locID, tag1, tag2, userID, opID, now); err != nil {
		t.Fatalf("multi-tag uq_mag_mov_op_sub failed: %v", err)
	}

	// Exact duplicate (same rfid_tag_id) still violates uq_mag_mov_op_sub (23505).
	expectSQLStateInSavepoint(t, ctx, tx, "sp_dup_rfid_op", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, rfid_tag_id, movement_kind, capture_method, qty_delta, qty_before, qty_after, actor_user_id, operation_id, occurred_at)
			VALUES ($1, $2, $3, $4, $5, 'purchase_in', 'rfid_uhf', 1, 2, 3, $6, $7, $8)
		`, mustUUIDv7(t), wsID, itemID, locID, tag1, userID, opID, now)
		return err
	})

	// 2. sync_operation_receipts resolution constraints & partial unresolved index.
	conflictOp := mustUUIDv7(t)
	appliedOp := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.sync_operation_receipts (workspace_id, operation_id, action, status, error_code, response_json)
		VALUES
			($1, $2, 'RecordMovement', 'conflict', 'INSUFFICIENT_STOCK', '{}'::jsonb),
			($1, $3, 'RecordMovement', 'applied', NULL, '{}'::jsonb)
	`, wsID, conflictOp, appliedOp); err != nil {
		t.Fatalf("seed sync_operation_receipts: %v", err)
	}

	// Resolving an applied receipt violates ck_mag_sor_res_status (23514).
	expectSQLStateInSavepoint(t, ctx, tx, "sp_resolve_applied", "23514", func() error {
		_, err := tx.Exec(ctx, `
			UPDATE magatzem.sync_operation_receipts
			SET resolved_at = $3, resolution_kind = 'discard', resolved_by_user_id = $4
			WHERE workspace_id = $1 AND operation_id = $2
		`, wsID, appliedOp, now, userID)
		return err
	})

	// Valid resolution on conflict receipt succeeds.
	replOp := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		UPDATE magatzem.sync_operation_receipts
		SET resolved_at = $3, resolution_kind = 'retry', resolution_note = 'Adjusted after count', resolved_by_user_id = $4, replacement_operation_id = $5
		WHERE workspace_id = $1 AND operation_id = $2
	`, wsID, conflictOp, now, userID, replOp); err != nil {
		t.Fatalf("resolve conflict receipt: %v", err)
	}

	var unresolved int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM magatzem.sync_operation_receipts
		WHERE workspace_id = $1 AND status IN ('conflict', 'rejected') AND resolved_at IS NULL
	`, wsID).Scan(&unresolved); err != nil {
		t.Fatalf("count unresolved: %v", err)
	}
	if unresolved != 0 {
		t.Fatalf("expected 0 unresolved receipts after resolution, got %d", unresolved)
	}
}
