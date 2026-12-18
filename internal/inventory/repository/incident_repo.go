package repository

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// IncidentFilter scopes paginated incident queries inside a workspace.
type IncidentFilter struct {
	Status       *domain.IncidentStatus
	IncidentType *domain.IncidentType
}

const incidentColumns = `id, workspace_id, incident_type, item_id, location_id,
	restock_order_id, batch_id, scan_session_id, unknown_epc, photo_media_id,
	notes, status, actor_user_id, resolved_by_user_id, created_at, resolved_at`

func scanIncident(s rowScanner) (domain.Incident, error) {
	var inc domain.Incident
	err := s.Scan(
		&inc.ID,
		&inc.WorkspaceID,
		&inc.IncidentType,
		&inc.ItemID,
		&inc.LocationID,
		&inc.RestockOrderID,
		&inc.BatchID,
		&inc.ScanSessionID,
		&inc.UnknownEPC,
		&inc.PhotoMediaID,
		&inc.Notes,
		&inc.Status,
		&inc.ActorUserID,
		&inc.ResolvedByUserID,
		&inc.CreatedAt,
		&inc.ResolvedAt,
	)
	return inc, err
}

// InsertIncident inserts a new open incident inside the caller's transaction.
func (r *PostgresRepository) InsertIncident(
	ctx context.Context,
	q db.DBTX,
	inc domain.Incident,
) (domain.Incident, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.incidents (
			id, workspace_id, incident_type, item_id, location_id,
			restock_order_id, batch_id, scan_session_id, unknown_epc, photo_media_id,
			notes, status, actor_user_id, resolved_by_user_id, created_at, resolved_at
		)
		VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, $10,
			$11, 'open', $12, NULL, $13, NULL
		)
		RETURNING `+incidentColumns,
		inc.ID, inc.WorkspaceID, string(inc.IncidentType), inc.ItemID, inc.LocationID,
		inc.RestockOrderID, inc.BatchID, inc.ScanSessionID, inc.UnknownEPC, inc.PhotoMediaID,
		inc.Notes, inc.ActorUserID, inc.CreatedAt,
	)
	saved, err := scanIncident(row)
	if err != nil {
		return domain.Incident{}, classifyPgError(err)
	}
	return saved, nil
}

// GetIncidentForUpdate locks and returns an incident scoped to workspaceID.
func (r *PostgresRepository) GetIncidentForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, incidentID uuid.UUID,
) (domain.Incident, error) {
	row := q.QueryRow(ctx, `
		SELECT `+incidentColumns+`
		FROM magatzem.incidents
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, incidentID)
	return scanIncident(row)
}

// ResolveIncident transitions a locked open incident to resolved or dismissed.
func (r *PostgresRepository) ResolveIncident(
	ctx context.Context,
	q db.DBTX,
	workspaceID, incidentID uuid.UUID,
	status domain.IncidentStatus,
	resolvedByUserID *uuid.UUID,
	notes *string,
	resolvedAt time.Time,
) (domain.Incident, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.incidents
		SET status = $3,
		    resolved_by_user_id = $4,
		    notes = COALESCE($5, notes),
		    resolved_at = $6
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+incidentColumns,
		workspaceID, incidentID, string(status), resolvedByUserID, notes, resolvedAt,
	)
	return scanIncident(row)
}

// ListIncidents returns paginated incidents matching filter within workspaceID.
func (r *PostgresRepository) ListIncidents(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	filter IncidentFilter,
	limit, offset int,
) ([]domain.Incident, int, error) {
	conds := []string{"workspace_id = $1"}
	args := []any{workspaceID}

	if filter.Status != nil {
		args = append(args, string(*filter.Status))
		conds = append(conds, fmt.Sprintf("status = $%d", len(args)))
	}
	if filter.IncidentType != nil {
		args = append(args, string(*filter.IncidentType))
		conds = append(conds, fmt.Sprintf("incident_type = $%d", len(args)))
	}
	where := strings.Join(conds, " AND ")

	var total int
	if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM magatzem.incidents WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, limit, offset)
	query := fmt.Sprintf(
		"SELECT "+incidentColumns+" FROM magatzem.incidents WHERE "+where+
			" ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d",
		len(args)-1, len(args),
	)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	incidents := []domain.Incident{}
	for rows.Next() {
		inc, err := scanIncident(rows)
		if err != nil {
			return nil, 0, err
		}
		incidents = append(incidents, inc)
	}
	return incidents, total, rows.Err()
}
