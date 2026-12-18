package db_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func mustUUIDv7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func expectSQLStateInSavepoint(t *testing.T, ctx context.Context, tx pgx.Tx, sp string, wantSQLState string, fn func() error) {
	t.Helper()
	if _, err := tx.Exec(ctx, fmt.Sprintf("SAVEPOINT %s", sp)); err != nil {
		t.Fatalf("savepoint %s: %v", sp, err)
	}
	err := fn()
	if _, rbErr := tx.Exec(ctx, fmt.Sprintf("ROLLBACK TO SAVEPOINT %s", sp)); rbErr != nil {
		t.Fatalf("rollback to savepoint %s: %v", sp, rbErr)
	}
	if err == nil {
		t.Fatalf("expected SQL error (%s) at savepoint %s, got nil", wantSQLState, sp)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected *pgconn.PgError at %s, got %T: %v", sp, err, err)
	}
	if wantSQLState != "" && pgErr.Code != wantSQLState {
		t.Fatalf("at %s got SQLSTATE %s (%s), want %s", sp, pgErr.Code, pgErr.Message, wantSQLState)
	}
}

func TestMigration0001IdentityWorkspacesMedia(t *testing.T) {
	pool, ctx := openTestPool(t)

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. UUIDv7 function accepts v7 and rejects v4.
	v7 := mustUUIDv7(t)
	v4 := uuid.New()
	var okV7, okV4 bool
	if err := tx.QueryRow(ctx, `SELECT magatzem.is_uuidv7($1), magatzem.is_uuidv7($2)`, v7, v4).Scan(&okV7, &okV4); err != nil {
		t.Fatalf("is_uuidv7 check: %v", err)
	}
	if !okV7 || okV4 {
		t.Fatalf("is_uuidv7(v7)=%v, is_uuidv7(v4)=%v; want true, false", okV7, okV4)
	}

	// 2. Users rejects non-UUIDv7 and duplicate email (case-insensitive).
	expectSQLStateInSavepoint(t, ctx, tx, "sp_user_v4", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, email, password_hash, full_name)
			VALUES ($1, 'bad@example.com', 'hash', 'Bad UUID')
		`, v4)
		return err
	})

	userID := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, password_hash, full_name)
		VALUES ($1, 'Owner@Example.com', 'hash1', 'Owner User')
	`, userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	expectSQLStateInSavepoint(t, ctx, tx, "sp_user_dup_email", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, email, password_hash, full_name)
			VALUES ($1, ' owner@example.com ', 'hash2', 'Dup User')
		`, mustUUIDv7(t))
		return err
	})

	// 3. Refresh tokens accept valid row and reject invalid hash / expires_at <= created_at.
	validHash := strings.Repeat("a", 64)
	now := time.Now().UTC()
	rtID := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.refresh_tokens (id, user_id, token_hash, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5)
	`, rtID, userID, validHash, now.Add(24*time.Hour), now); err != nil {
		t.Fatalf("insert refresh_token: %v", err)
	}

	expectSQLStateInSavepoint(t, ctx, tx, "sp_rt_bad_exp", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.refresh_tokens (id, user_id, token_hash, expires_at, created_at)
			VALUES ($1, $2, $3, $4, $5)
		`, mustUUIDv7(t), userID, strings.Repeat("b", 64), now, now)
		return err
	})

	// 4. Workspaces & workspace_members enforce ck_mag_members_owner_all.
	wsID := mustUUIDv7(t)
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Almacen Central', 'America/Caracas', 'USD')
	`, wsID); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}

	expectSQLStateInSavepoint(t, ctx, tx, "sp_owner_partial", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.workspace_members
				(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
			VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'none', 'granted')
		`, mustUUIDv7(t), wsID, userID)
		return err
	})

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.workspace_members
			(id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustUUIDv7(t), wsID, userID); err != nil {
		t.Fatalf("insert owner member: %v", err)
	}

	// 5. Integration tokens validate scopes and token_hash.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_itok_bad_scope", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.integration_tokens
				(id, workspace_id, name, token_prefix, token_hash, scopes, created_by_user_id)
			VALUES ($1, $2, 'Zebra', 'mgz_1234', $3, ARRAY['admin:all']::text[], $4)
		`, mustUUIDv7(t), wsID, strings.Repeat("c", 64), userID)
		return err
	})

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens
			(id, workspace_id, name, token_prefix, token_hash, scopes, created_by_user_id)
		VALUES ($1, $2, 'Zebra Dock 1', 'mgz_1234', $3, ARRAY['rfid:ingest','inventory:read']::text[], $4)
	`, mustUUIDv7(t), wsID, strings.Repeat("d", 64), userID); err != nil {
		t.Fatalf("insert integration_token: %v", err)
	}

	// 6. Media assets enforce byte_size > 0 and sha256 format.
	expectSQLStateInSavepoint(t, ctx, tx, "sp_media_zero_size", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.media_assets
				(id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, sha256, created_by_user_id)
			VALUES ($1, $2, 'magatzem-media', 'k1', 'item_photo', 'image/webp', 0, $3, $4)
		`, mustUUIDv7(t), wsID, strings.Repeat("e", 64), userID)
		return err
	})

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.media_assets
			(id, workspace_id, bucket, object_key, purpose, mime_type, byte_size, sha256, created_by_user_id)
		VALUES ($1, $2, 'magatzem-media', 'workspaces/w/item_photo/2026/12/m1.webp', 'item_photo', 'image/webp', 1024, $3, $4)
	`, mustUUIDv7(t), wsID, strings.Repeat("f", 64), userID); err != nil {
		t.Fatalf("insert media_asset: %v", err)
	}
}
