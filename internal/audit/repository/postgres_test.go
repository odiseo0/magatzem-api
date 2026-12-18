package repository_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/odiseo0/magatzem-api/internal/audit/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/migrations"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func TestAuditRepositoryValidatesAndTrimsInsideRolledBackTx(t *testing.T) {
	cfg, err := config.LoadDatabase()
	if err != nil {
		t.Fatalf("LoadDatabase: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	if _, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	repo := repository.NewPostgresRepository()
	wsID := mustV7(t)
	userID := mustV7(t)
	entityID := mustV7(t)

	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, password_hash, full_name, status)
		VALUES ($1, 'audit-repo-test@magatzem.test', 'h', 'Audit Tester', 'active')
	`, userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Audit WS', 'UTC', 'USD')
	`, wsID); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	// Reject non-UUIDv7 fields before SQL execution.
	v4 := uuid.New()
	if err := repo.Record(ctx, tx, repository.Event{
		WorkspaceID: v4,
		EventType:   "item.created",
		EntityType:  "item",
	}); err == nil || !strings.Contains(err.Error(), "workspace_id") {
		t.Fatalf("expected non-v7 workspace_id rejection, got %v", err)
	}
	if err := repo.Record(ctx, tx, repository.Event{
		WorkspaceID: wsID,
		EntityID:    &v4,
		EventType:   "item.created",
		EntityType:  "item",
	}); err == nil || !strings.Contains(err.Error(), "entity_id") {
		t.Fatalf("expected non-v7 entity_id rejection, got %v", err)
	}
	if err := repo.Record(ctx, tx, repository.Event{
		WorkspaceID: wsID,
		EventType:   "   ",
		EntityType:  "item",
	}); err == nil {
		t.Fatal("expected blank event_type rejection")
	}

	evID := mustV7(t)
	if err := repo.Record(ctx, tx, repository.Event{
		ID:          evID,
		WorkspaceID: wsID,
		ActorUserID: &userID,
		EventType:   "  workspace.member_permissions_updated  ",
		EntityType:  "  workspace_member  ",
		EntityID:    &entityID,
		Metadata:    map[string]any{"version": 2},
		OccurredAt:  time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Record valid audit event: %v", err)
	}

	var storedEventType, storedEntityType string
	if err := tx.QueryRow(ctx, `
		SELECT event_type, entity_type
		FROM magatzem.audit_events
		WHERE id = $1
	`, evID).Scan(&storedEventType, &storedEntityType); err != nil {
		t.Fatalf("query recorded audit event: %v", err)
	}
	if storedEventType != "workspace.member_permissions_updated" || storedEntityType != "workspace_member" {
		t.Fatalf("expected trimmed values, got (%q, %q)", storedEventType, storedEntityType)
	}
}
