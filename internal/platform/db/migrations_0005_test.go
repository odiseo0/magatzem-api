package db_test

import (
	"testing"

	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func TestMigration0005AuthentikOIDCIdentity(t *testing.T) {
	pool, ctx := openTestPool(t)

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. Confirm refresh_tokens table no longer exists.
	var rtExists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'magatzem' AND table_name = 'refresh_tokens'
		)
	`).Scan(&rtExists); err != nil {
		t.Fatalf("check refresh_tokens absence: %v", err)
	}
	if rtExists {
		t.Fatal("magatzem.refresh_tokens should have been dropped by migration 0005")
	}

	// 2. Valid OIDC user with password_hash NULL and paired (auth_issuer, external_subject).
	const issuer = "https://auth.example.com/application/o/magatzem/"
	const sub = "authentik-sub-001"
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name)
		VALUES ($1, $2, $3, 'oidc@example.com', NULL, 'OIDC User')
	`, mustUUIDv7(t), issuer, sub); err != nil {
		t.Fatalf("insert OIDC user: %v", err)
	}

	// 3. Reject half-populated OIDC identity in both directions (ck_mag_users_oidc_pair).
	expectSQLStateInSavepoint(t, ctx, tx, "sp_oidc_half_pair", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name)
			VALUES ($1, $2, NULL, 'half@example.com', NULL, 'Half Pair')
		`, mustUUIDv7(t), issuer)
		return err
	})
	expectSQLStateInSavepoint(t, ctx, tx, "sp_oidc_half_pair_rev", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name)
			VALUES ($1, NULL, 'only-sub', 'halfrev@example.com', NULL, 'Half Pair Rev')
		`, mustUUIDv7(t))
		return err
	})

	// 4. Reject blank password_hash (ck_mag_users_pw_ne).
	expectSQLStateInSavepoint(t, ctx, tx, "sp_oidc_blank_pw", "23514", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, email, password_hash, full_name)
			VALUES ($1, 'blankpw@example.com', '   ', 'Blank PW')
		`, mustUUIDv7(t))
		return err
	})

	// 5. Reject duplicate (auth_issuer, external_subject) (uq_mag_users_oidc_sub).
	expectSQLStateInSavepoint(t, ctx, tx, "sp_oidc_dup_sub", "23505", func() error {
		_, err := tx.Exec(ctx, `
			INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name)
			VALUES ($1, $2, $3, 'other@example.com', NULL, 'Dup Sub')
		`, mustUUIDv7(t), issuer, sub)
		return err
	})
}
