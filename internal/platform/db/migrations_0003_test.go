package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/migrations"
)

func TestMigration0003KardexSyncAuditGrants(t *testing.T) {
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
	locID := mustUUIDv7(t)
	itemID := mustUUIDv7(t)
	batch1 := mustUUIDv7(t)
	batch2 := mustUUIDv7(t)

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, password_hash, full_name)
		VALUES ($1, 'kardex@example.com', 'hash', 'Kardex Tester')
	`, userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name) VALUES ($1, 'WS Kardex')`, wsID); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.locations (id, workspace_id, name, code, location_type, qr_token)
		VALUES ($1, $2, 'Bin 1', 'B-01', 'bin', 'qr-b1')
	`, locID, wsID); err != nil {
		t.Fatalf("insert location: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.items (id, workspace_id, qr_token, name, item_kind, category, base_unit)
		VALUES ($1, $2, 'qr-item-k', 'Reactivo', 'expirable_consumable', 'Lab', 'bottle')
	`, itemID, wsID); err != nil {
		t.Fatalf("insert item: %v", err)
	}
	exp1 := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	exp2 := time.Date(2027, 3, 20, 0, 0, 0, 0, time.UTC)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
		VALUES ($1, $2, $3, $4, 'L1', $5, 2, 'active'),
		       ($6, $2, $3, $4, 'L2', $7, 5, 'active')
	`, batch1, wsID, itemID, locID, exp1, batch2, exp2); err != nil {
		t.Fatalf("insert batches: %v", err)
	}

	// 1. Append valid Kardex movement, then verify UPDATE and DELETE are blocked by trigger.
	mov1 := mustUUIDv7(t)
	opID := mustUUIDv7(t)
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.inventory_movements
			(id, workspace_id, item_id, location_id, batch_id, movement_kind, capture_method, qty_delta, qty_before, qty_after, actor_user_id, operation_id, occurred_at)
		VALUES ($1, $2, $3, $4, $5, 'usage_out', 'qr', -2, 7, 5, $6, $7, $8)
	`, mov1, wsID, itemID, locID, batch1, userID, opID, now); err != nil {
		t.Fatalf("insert first inventory_movement: %v", err)
	}

	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_update", "23001", func() error {
		_, err := tx.Exec(ctx, `UPDATE magatzem.inventory_movements SET qty_delta = -1 WHERE id = $1`, mov1)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_delete", "23001", func() error {
		_, err := tx.Exec(ctx, `DELETE FROM magatzem.inventory_movements WHERE id = $1`, mov1)
		return err
	})

	// 2. Multi-batch FEFO split under the same operation_id succeeds for different batch_id, rejects duplicate batch_id.
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.inventory_movements
			(id, workspace_id, item_id, location_id, batch_id, movement_kind, capture_method, qty_delta, qty_before, qty_after, actor_user_id, operation_id, occurred_at)
		VALUES ($1, $2, $3, $4, $5, 'usage_out', 'qr', -1, 5, 4, $6, $7, $8)
	`, mustUUIDv7(t), wsID, itemID, locID, batch2, userID, opID, now); err != nil {
		t.Fatalf("insert second FEFO batch split: %v", err)
	}

	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_dup_op_batch", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, batch_id, movement_kind, capture_method, qty_delta, qty_before, qty_after, actor_user_id, operation_id, occurred_at)
			VALUES ($1, $2, $3, $4, $5, 'usage_out', 'qr', -1, 4, 3, $6, $7, $8)
		`, mustUUIDv7(t), wsID, itemID, locID, batch2, userID, opID, now)
		return err
	})

	// 3. Reject arithmetic mismatch and missing actor/integration_token.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_math", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, movement_kind, qty_delta, qty_before, qty_after, actor_user_id, occurred_at)
			VALUES ($1, $2, $3, $4, 'purchase_in', 5, 4, 10, $5, $6)
		`, mustUUIDv7(t), wsID, itemID, locID, userID, now)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_mov_no_actor", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.inventory_movements
				(id, workspace_id, item_id, location_id, movement_kind, qty_delta, qty_before, qty_after, occurred_at)
			VALUES ($1, $2, $3, $4, 'purchase_in', 5, 4, 9, $5)
		`, mustUUIDv7(t), wsID, itemID, locID, now)
		return err
	})

	// 4. Sync change log, operation receipts, and audit events.
	var seq1, seq2 int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO magatzem.sync_change_log (workspace_id, audience, entity_type, entity_id, change_kind, payload_json)
		VALUES ($1, 'inventory', 'item', $2, 'upsert', '{"name":"Reactivo"}'::jsonb)
		RETURNING seq
	`, wsID, itemID).Scan(&seq1); err != nil {
		t.Fatalf("insert sync_change_log 1: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO magatzem.sync_change_log (workspace_id, audience, entity_type, entity_id, change_kind, payload_json)
		VALUES ($1, 'inventory', 'item', $2, 'upsert', '{"name":"Reactivo v2"}'::jsonb)
		RETURNING seq
	`, wsID, itemID).Scan(&seq2); err != nil {
		t.Fatalf("insert sync_change_log 2: %v", err)
	}
	if seq2 <= seq1 {
		t.Fatalf("expected monotonic seq2 > seq1, got %d <= %d", seq2, seq1)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.sync_operation_receipts (workspace_id, operation_id, action, status, response_json)
		VALUES ($1, $2, 'RecordMovement', 'applied', '{"status":"applied"}'::jsonb)
	`, wsID, opID); err != nil {
		t.Fatalf("insert sync_operation_receipt: %v", err)
	}
	expectSQLStateInSavepoint(t, ctx, tx, "sp_receipt_dup", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.sync_operation_receipts (workspace_id, operation_id, action, status, response_json)
			VALUES ($1, $2, 'RecordMovement', 'applied', '{}'::jsonb)
		`, wsID, opID)
		return err
	})

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.audit_events (id, workspace_id, actor_user_id, event_type, entity_type, entity_id, metadata_json)
		VALUES ($1, $2, $3, 'movement.recorded', 'inventory_movement', $4, '{"qtyDelta":-2}'::jsonb)
	`, mustUUIDv7(t), wsID, userID, mov1); err != nil {
		t.Fatalf("insert audit_event: %v", err)
	}

	// 5. Verify magatzem_runtime privileges when role exists.
	var roleExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'magatzem_runtime')`).Scan(&roleExists); err != nil {
		t.Fatalf("check magatzem_runtime role: %v", err)
	}
	if roleExists {
		var canSel, canIns, canUpd, canDel, canTrunc bool
		if err := tx.QueryRow(ctx, `
			SELECT has_table_privilege('magatzem_runtime', 'magatzem.inventory_movements', 'SELECT'),
			       has_table_privilege('magatzem_runtime', 'magatzem.inventory_movements', 'INSERT'),
			       has_table_privilege('magatzem_runtime', 'magatzem.inventory_movements', 'UPDATE'),
			       has_table_privilege('magatzem_runtime', 'magatzem.inventory_movements', 'DELETE'),
			       has_table_privilege('magatzem_runtime', 'magatzem.inventory_movements', 'TRUNCATE')
		`).Scan(&canSel, &canIns, &canUpd, &canDel, &canTrunc); err != nil {
			t.Fatalf("check magatzem_runtime privileges: %v", err)
		}
		if !canSel || !canIns || canUpd || canDel || canTrunc {
			t.Fatalf("unexpected magatzem_runtime privileges on inventory_movements: select=%v insert=%v update=%v delete=%v truncate=%v",
				canSel, canIns, canUpd, canDel, canTrunc)
		}
	}
}

func TestSchemaIntegrityAudit(t *testing.T) {
	pool, ctx := openTestPool(t)

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// 1. All 8 migrations must be recorded.
	expectedMigrations := []string{
		"0001_identity_workspaces_media.sql",
		"0002_catalog_stock_batches_operations.sql",
		"0003_kardex_sync_audit_grants.sql",
		"0004_integrity_hardening.sql",
		"0005_authentik_oidc_identity.sql",
		"0006_users_oidc_pair_strict.sql",
		"0007_phase2_kardex_sync_hardening.sql",
		"0008_imports_exports_media_purposes.sql",
	}
	for _, m := range expectedMigrations {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM magatzem.schema_migrations WHERE version = $1)`, m).Scan(&exists); err != nil {
			t.Fatalf("check schema_migrations %s: %v", m, err)
		}
		if !exists {
			t.Fatalf("migration %s missing from magatzem.schema_migrations", m)
		}
	}

	// 2. Verify all 28 tables exist in schema magatzem (24 in v1 + 4 added in 0008).
	var tableCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = 'magatzem' AND table_type = 'BASE TABLE'
	`).Scan(&tableCount); err != nil {
		t.Fatalf("count tables: %v", err)
	}
	if tableCount != 28 {
		t.Fatalf("magatzem table count = %d, want 28", tableCount)
	}

	// 3. Verify all constraints, indexes, and triggers in magatzem respect PostgreSQL 63-byte NAMEDATALEN.
	var overLimit int
	if err := pool.QueryRow(ctx, `
		SELECT (
			SELECT COUNT(*) FROM pg_constraint c
			JOIN pg_namespace n ON n.oid = c.connamespace
			WHERE n.nspname = 'magatzem' AND char_length(c.conname) > 63
		) + (
			SELECT COUNT(*) FROM pg_indexes
			WHERE schemaname = 'magatzem' AND char_length(indexname) > 63
		) + (
			SELECT COUNT(*) FROM pg_trigger t
			JOIN pg_class cl ON cl.oid = t.tgrelid
			JOIN pg_namespace n ON n.oid = cl.relnamespace
			WHERE n.nspname = 'magatzem' AND NOT t.tgisinternal AND char_length(t.tgname) > 63
		)
	`).Scan(&overLimit); err != nil {
		t.Fatalf("check identifier lengths: %v", err)
	}
	if overLimit != 0 {
		t.Fatalf("found %d identifiers exceeding 63 characters", overLimit)
	}

	// 4. Confirm zero synthetic test rows remain committed in core tables.
	// Hold exclusive advisory lock so concurrent package tests finish cleanup before counting.
	dbtest.HoldExclusiveDBLock(t, pool)
	auditCtx, cancelAudit := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelAudit()

	var usersCnt, wsCnt, movCnt int
	if err := pool.QueryRow(auditCtx, `
		SELECT (SELECT COUNT(*) FROM magatzem.users),
		       (SELECT COUNT(*) FROM magatzem.workspaces),
		       (SELECT COUNT(*) FROM magatzem.inventory_movements)
	`).Scan(&usersCnt, &wsCnt, &movCnt); err != nil {
		t.Fatalf("count residual rows: %v", err)
	}
	if usersCnt != 0 || wsCnt != 0 || movCnt != 0 {
		t.Fatalf("unexpected residual rows: users=%d workspaces=%d movements=%d", usersCnt, wsCnt, movCnt)
	}
}
