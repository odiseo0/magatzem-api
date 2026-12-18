package db_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func TestMigration0008ImportsExportsAndMediaPurposes(t *testing.T) {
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

	var count0008 int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM magatzem.schema_migrations WHERE version = '0008_imports_exports_media_purposes.sql'`).Scan(&count0008); err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	if count0008 != 1 {
		t.Fatalf("expected 0008 recorded once, got %d", count0008)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ws1 := mustUUIDv7(t)
	ws2 := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	importMedia := mustUUIDv7(t)
	exportMedia := mustUUIDv7(t)
	otherWsMedia := mustUUIDv7(t)

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES ($1, 'https://auth.test/', 'sub-mig0008', 'mig0008@magatzem.test', NULL, 'Mig 0008', 'active')
	`, userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Mig0008 WS1', 'UTC', 'USD'), ($2, 'Mig0008 WS2', 'UTC', 'USD')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}

	// 1. media_assets accepts import_file and export_report purposes.
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.media_assets
			(id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, status, created_by_user_id)
		VALUES
			($1, $4, 'bkt', 'k-imp-1', 'import_file', 'text/csv', 128, 'ready', $6),
			($2, $4, 'bkt', 'k-exp-1', 'export_report', 'application/pdf', 256, 'ready', $6),
			($3, $5, 'bkt', 'k-imp-2', 'import_file', 'text/csv', 128, 'ready', $6)
	`, importMedia, exportMedia, otherWsMedia, ws1, ws2, userID); err != nil {
		t.Fatalf("insert Phase 3 media_assets: %v", err)
	}

	// 2. import_jobs rejects cross-workspace source_media_id (23503) and invalid initial_stock mode (23514).
	expectSQLStateInSavepoint(t, ctx, tx, "sp_ij_cross_ws_media", "23503", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.import_jobs (id, workspace_id, entity_kind, source_media_id, file_format, created_by_user_id)
			VALUES ($1, $2, 'items', $3, 'csv', $4)
		`, mustUUIDv7(t), ws1, otherWsMedia, userID)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_ij_init_upsert", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.import_jobs (id, workspace_id, entity_kind, source_media_id, file_format, import_mode, created_by_user_id)
			VALUES ($1, $2, 'initial_stock', $3, 'csv', 'upsert', $4)
		`, mustUUIDv7(t), ws1, importMedia, userID)
		return err
	})

	jobID := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.import_jobs (id, workspace_id, entity_kind, source_media_id, file_format, created_by_user_id)
		VALUES ($1, $2, 'items', $3, 'csv', $4)
	`, jobID, ws1, importMedia, userID); err != nil {
		t.Fatalf("insert import_job: %v", err)
	}

	// 3. import_job_rows enforces UUIDv7 row_operation_id, unique row_number, and valid row_status.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_ijr_v4_op", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.import_job_rows (id, workspace_id, import_job_id, row_number, row_operation_id, row_status)
			VALUES ($1, $2, $3, 1, $4, 'valid')
		`, mustUUIDv7(t), ws1, jobID, uuid.New())
		return err
	})
	rowOp := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.import_job_rows (id, workspace_id, import_job_id, row_number, row_operation_id, row_status, committed_entity_id)
		VALUES ($1, $2, $3, 1, $4, 'committed', $5)
	`, mustUUIDv7(t), ws1, jobID, rowOp, mustUUIDv7(t)); err != nil {
		t.Fatalf("insert import_job_row: %v", err)
	}

	// 4. import_mapping_templates enforces case-insensitive unique name per (workspace_id, entity_kind).
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.import_mapping_templates (id, workspace_id, entity_kind, name, mapping_json, created_by_user_id)
		VALUES ($1, $2, 'items', 'Proveedor Acme', '{"SKU":"sku"}'::jsonb, $3)
	`, mustUUIDv7(t), ws1, userID); err != nil {
		t.Fatalf("insert import_mapping_template: %v", err)
	}
	expectSQLStateInSavepoint(t, ctx, tx, "sp_imt_dup_name", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.import_mapping_templates (id, workspace_id, entity_kind, name, mapping_json, created_by_user_id)
			VALUES ($1, $2, 'items', ' proveedor acme ', '{"SKU":"sku"}'::jsonb, $3)
		`, mustUUIDv7(t), ws1, userID)
		return err
	})

	// 5. export_jobs enforces composite FK to media_assets and finite expires_at.
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.export_jobs (id, workspace_id, report_kind, format, status, result_media_id, expires_at, created_by_user_id)
		VALUES ($1, $2, 'weekly_kpis', 'pdf', 'completed', $3, $4, $5)
	`, mustUUIDv7(t), ws1, exportMedia, time.Now().UTC().Add(7*24*time.Hour), userID); err != nil {
		t.Fatalf("insert export_job: %v", err)
	}

	// 6. Verify magatzem_runtime privileges on all 4 new tables when role exists.
	var roleExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'magatzem_runtime')`).Scan(&roleExists); err != nil {
		t.Fatalf("check magatzem_runtime role: %v", err)
	}
	if roleExists {
		for _, tbl := range []string{
			"magatzem.import_jobs",
			"magatzem.import_job_rows",
			"magatzem.import_mapping_templates",
			"magatzem.export_jobs",
		} {
			var canSel, canIns, canUpd, canDel bool
			if err := tx.QueryRow(ctx, `
				SELECT has_table_privilege('magatzem_runtime', $1, 'SELECT'),
				       has_table_privilege('magatzem_runtime', $1, 'INSERT'),
				       has_table_privilege('magatzem_runtime', $1, 'UPDATE'),
				       has_table_privilege('magatzem_runtime', $1, 'DELETE')
			`, tbl).Scan(&canSel, &canIns, &canUpd, &canDel); err != nil {
				t.Fatalf("check privileges on %s: %v", tbl, err)
			}
			if !canSel || !canIns || !canUpd || !canDel {
				t.Fatalf("unexpected magatzem_runtime privileges on %s: select=%v insert=%v update=%v delete=%v",
					tbl, canSel, canIns, canUpd, canDel)
			}
		}
	}
}
