package db_test

import (
	"testing"
	"time"

	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func TestMigration0002CatalogStockBatchesOperations(t *testing.T) {
	pool, ctx := openTestPool(t)

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	wsA := mustUUIDv7(t)
	wsB := mustUUIDv7(t)
	for i, ws := range []any{wsA, wsB} {
		if _, err := tx.Exec(ctx, `INSERT INTO magatzem.workspaces (id, name) VALUES ($1, $2)`, ws, "WS_"+string(rune('A'+i))); err != nil {
			t.Fatalf("insert workspace: %v", err)
		}
	}

	locA := mustUUIDv7(t)
	locB := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.locations (id, workspace_id, name, code, location_type, qr_token)
		VALUES ($1, $2, 'Shelf A1', 'A-01', 'rack', 'qr-a1'),
		       ($3, $4, 'Shelf B1', 'B-01', 'rack', 'qr-b1')
	`, locA, wsA, locB, wsB); err != nil {
		t.Fatalf("insert locations: %v", err)
	}

	// 1. Cross-workspace composite FK must reject item in wsA referencing location in wsB.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_cross_ws_loc", "23503", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.items
				(id, workspace_id, qr_token, name, item_kind, category, base_unit, default_location_id)
			VALUES ($1, $2, 'qr-item-x', 'Guantes', 'consumable', 'PPE', 'box', $3)
		`, mustUUIDv7(t), wsA, locB)
		return err
	})

	// 2. Items domain checks: par_level < min_stock, asset_status on consumable, cost without currency.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_item_par", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.items
				(id, workspace_id, qr_token, name, item_kind, category, base_unit, min_stock, par_level)
			VALUES ($1, $2, 'qr-item-1', 'Tornillos', 'consumable', 'Hardware', 'box', 10, 5)
		`, mustUUIDv7(t), wsA)
		return err
	})

	expectSQLStateInSavepoint(t, ctx, tx, "sp_item_asset_kind", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.items
				(id, workspace_id, qr_token, name, item_kind, category, base_unit, asset_status)
			VALUES ($1, $2, 'qr-item-2', 'Tornillos', 'consumable', 'Hardware', 'box', 'operational')
		`, mustUUIDv7(t), wsA)
		return err
	})

	expectSQLStateInSavepoint(t, ctx, tx, "sp_item_money_curr", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.items
				(id, workspace_id, qr_token, name, item_kind, category, base_unit, last_unit_cost)
			VALUES ($1, $2, 'qr-item-3', 'Tornillos', 'consumable', 'Hardware', 'box', 12.50)
		`, mustUUIDv7(t), wsA)
		return err
	})

	itemID := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.items
			(id, workspace_id, sku, barcode, qr_token, name, item_kind, category, base_unit, min_stock, par_level, default_location_id, last_unit_cost, currency)
		VALUES ($1, $2, 'SKU-EXP-1', '7501234567890', 'qr-exp-1', 'Amoxicilina 500mg', 'expirable_consumable', 'Pharma', 'box', 5, 20, $3, 8.40, 'USD')
	`, itemID, wsA, locA); err != nil {
		t.Fatalf("insert expirable item: %v", err)
	}

	// 3. Stock balances reject negative qty_on_hand.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_bal_neg", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.stock_balances (workspace_id, item_id, location_id, qty_on_hand)
			VALUES ($1, $2, $3, -1)
		`, wsA, itemID, locA)
		return err
	})

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.stock_balances (workspace_id, item_id, location_id, qty_on_hand)
		VALUES ($1, $2, $3, 12)
	`, wsA, itemID, locA); err != nil {
		t.Fatalf("insert stock_balance: %v", err)
	}

	// 4. Batches enforce status vs qty_remaining invariants.
	expDate := time.Date(2027, 6, 30, 0, 0, 0, 0, time.UTC)
	expectSQLStateInSavepoint(t, ctx, tx, "sp_batch_active_zero", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
			VALUES ($1, $2, $3, $4, 'LOT-0', $5, 0, 'active')
		`, mustUUIDv7(t), wsA, itemID, locA, expDate)
		return err
	})

	expectSQLStateInSavepoint(t, ctx, tx, "sp_batch_dep_nonzero", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
			VALUES ($1, $2, $3, $4, 'LOT-1', $5, 3, 'depleted')
		`, mustUUIDv7(t), wsA, itemID, locA, expDate)
		return err
	})

	batchID := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.batches (id, workspace_id, item_id, location_id, batch_code, expires_at, qty_remaining, status)
		VALUES ($1, $2, $3, $4, 'LOT-2027', $5, 12, 'active')
	`, batchID, wsA, itemID, locA, expDate); err != nil {
		t.Fatalf("insert batch: %v", err)
	}

	// 5. RFID tags enforce ck_mag_rfid_target and case-insensitive EPC uniqueness.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_rfid_target", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, item_id)
			VALUES ($1, $2, 'E280117000000001', 'uhf', 'batch', $3)
		`, mustUUIDv7(t), wsA, itemID)
		return err
	})

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, item_id, batch_id)
		VALUES ($1, $2, 'e280117000000001', 'uhf', 'batch', $3, $4)
	`, mustUUIDv7(t), wsA, itemID, batchID); err != nil {
		t.Fatalf("insert rfid_tag: %v", err)
	}

	expectSQLStateInSavepoint(t, ctx, tx, "sp_rfid_dup_epc", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.rfid_tags (id, workspace_id, epc, tag_type, target_type, item_id, batch_id)
			VALUES ($1, $2, 'E280117000000001', 'uhf', 'batch', $3, $4)
		`, mustUUIDv7(t), wsA, itemID, batchID)
		return err
	})

	// 6. Verify FEFO index ix_mag_batches_fefo exists.
	var fefoIdxExists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'magatzem'
			  AND tablename = 'batches'
			  AND indexname = 'ix_mag_batches_fefo'
		)
	`).Scan(&fefoIdxExists); err != nil {
		t.Fatalf("check ix_mag_batches_fefo: %v", err)
	}
	if !fefoIdxExists {
		t.Fatal("expected index magatzem.ix_mag_batches_fefo to exist")
	}
}
