package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// Event represents an immutable audit log entry inside magatzem.audit_events.
type Event struct {
	ID                 uuid.UUID
	WorkspaceID        uuid.UUID
	ActorUserID        *uuid.UUID
	IntegrationTokenID *uuid.UUID
	EventType          string
	EntityType         string
	EntityID           *uuid.UUID
	Metadata           map[string]any
	OccurredAt         time.Time
}

// PostgresRepository writes audit events using a caller-supplied db.DBTX.
type PostgresRepository struct{}

// NewPostgresRepository creates an audit PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

func isValidUUIDv7(id uuid.UUID) bool {
	return id != uuid.Nil && id.Version() == 7 && id.Variant() == uuid.RFC4122
}

// Record inserts an audit event inside the caller's transaction.
func (r *PostgresRepository) Record(ctx context.Context, q db.DBTX, ev Event) error {
	if !isValidUUIDv7(ev.WorkspaceID) {
		return errors.New("audit event workspace_id must be a valid UUIDv7")
	}
	if ev.ID != uuid.Nil && !isValidUUIDv7(ev.ID) {
		return errors.New("audit event id must be a valid UUIDv7")
	}
	if ev.ActorUserID != nil && !isValidUUIDv7(*ev.ActorUserID) {
		return errors.New("audit event actor_user_id must be a valid UUIDv7")
	}
	if ev.IntegrationTokenID != nil && !isValidUUIDv7(*ev.IntegrationTokenID) {
		return errors.New("audit event integration_token_id must be a valid UUIDv7")
	}
	if ev.EntityID != nil && !isValidUUIDv7(*ev.EntityID) {
		return errors.New("audit event entity_id must be a valid UUIDv7")
	}

	eventType := strings.TrimSpace(ev.EventType)
	entityType := strings.TrimSpace(ev.EntityType)
	if eventType == "" || entityType == "" {
		return errors.New("audit event type and entity_type are required")
	}
	id := ev.ID
	if id == uuid.Nil {
		var err error
		id, err = uuid.NewV7()
		if err != nil {
			return fmt.Errorf("generate audit event id: %w", err)
		}
	}
	occurredAt := ev.OccurredAt.UTC()
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}

	metaJSON := []byte("{}")
	if len(ev.Metadata) > 0 {
		var err error
		metaJSON, err = json.Marshal(ev.Metadata)
		if err != nil {
			return fmt.Errorf("marshal audit metadata: %w", err)
		}
	}

	_, err := q.Exec(ctx, `
		INSERT INTO magatzem.audit_events
			(id, workspace_id, actor_user_id, integration_token_id, event_type, entity_type, entity_id, metadata_json, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9)
	`, id, ev.WorkspaceID, ev.ActorUserID, ev.IntegrationTokenID, eventType, entityType, ev.EntityID, string(metaJSON), occurredAt)
	return err
}
