package application

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// SyncChangeAppender abstracts workspace-serialized sync_change_log emission inside a transaction.
type SyncChangeAppender interface {
	AppendSyncChange(ctx context.Context, q db.DBTX, workspaceID uuid.UUID, audience, entityType string, entityID uuid.UUID, changeKind string, payload any, occurredAt time.Time) (int64, error)
}

// PendingSyncChange buffers a sync_change_log entry until all row locks in an orchestrator transaction are held.
type PendingSyncChange struct {
	WorkspaceID uuid.UUID
	Audience    string
	EntityType  string
	EntityID    uuid.UUID
	ChangeKind  string
	Payload     any
	OccurredAt  time.Time
}

// SyncChangeCollector accumulates PendingSyncChange records in order so multi-step orchestrators
// acquire pg_advisory_xact_lock('mag_sync_log') only once at the very end of the transaction.
type SyncChangeCollector struct {
	entries []PendingSyncChange
}

// Len returns the number of currently buffered sync changes.
func (c *SyncChangeCollector) Len() int {
	if c == nil {
		return 0
	}
	return len(c.entries)
}

// Truncate discards buffered sync changes appended after savepoint length n.
func (c *SyncChangeCollector) Truncate(n int) {
	if c == nil || n < 0 || n >= len(c.entries) {
		return
	}
	c.entries = c.entries[:n]
}

type deferredSyncContextKey struct{}

// WithDeferredSyncChanges attaches a SyncChangeCollector to ctx and returns the derived context,
// collector, and whether this caller owns (created) the collector and must flush it.
func WithDeferredSyncChanges(ctx context.Context) (context.Context, *SyncChangeCollector, bool) {
	if existing, ok := ctx.Value(deferredSyncContextKey{}).(*SyncChangeCollector); ok && existing != nil {
		return ctx, existing, false
	}
	c := &SyncChangeCollector{}
	return context.WithValue(ctx, deferredSyncContextKey{}, c), c, true
}

// EmitSyncChange buffers a sync_change_log entry when a deferred collector is attached to ctx,
// otherwise appends it immediately via appender inside tx.
func EmitSyncChange(
	ctx context.Context,
	tx db.DBTX,
	appender SyncChangeAppender,
	workspaceID uuid.UUID,
	audience, entityType string,
	entityID uuid.UUID,
	changeKind string,
	payload any,
	occurredAt time.Time,
) (int64, error) {
	if c, ok := ctx.Value(deferredSyncContextKey{}).(*SyncChangeCollector); ok && c != nil {
		c.entries = append(c.entries, PendingSyncChange{
			WorkspaceID: workspaceID,
			Audience:    audience,
			EntityType:  entityType,
			EntityID:    entityID,
			ChangeKind:  changeKind,
			Payload:     payload,
			OccurredAt:  occurredAt,
		})
		return 0, nil
	}
	return appender.AppendSyncChange(ctx, tx, workspaceID, audience, entityType, entityID, changeKind, payload, occurredAt)
}

func emitSyncChange(
	ctx context.Context,
	tx db.DBTX,
	appender SyncChangeAppender,
	workspaceID uuid.UUID,
	audience, entityType string,
	entityID uuid.UUID,
	changeKind string,
	payload any,
	occurredAt time.Time,
) (int64, error) {
	return EmitSyncChange(ctx, tx, appender, workspaceID, audience, entityType, entityID, changeKind, payload, occurredAt)
}

// FlushDeferredSyncChanges appends all buffered changes via appender in exact emission order and returns the max seq.
func FlushDeferredSyncChanges(ctx context.Context, tx db.DBTX, appender SyncChangeAppender, collector *SyncChangeCollector) (int64, error) {
	if collector == nil || len(collector.entries) == 0 {
		return 0, nil
	}
	var maxSeq int64
	for _, entry := range collector.entries {
		seq, err := appender.AppendSyncChange(ctx, tx, entry.WorkspaceID, entry.Audience, entry.EntityType, entry.EntityID, entry.ChangeKind, entry.Payload, entry.OccurredAt)
		if err != nil {
			return 0, err
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	collector.entries = nil
	return maxSeq, nil
}
