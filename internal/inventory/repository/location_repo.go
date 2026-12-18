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

// LocationFilter scopes location queries inside a workspace.
type LocationFilter struct {
	RootOnly     bool
	ParentID     *uuid.UUID
	LocationType *domain.LocationType
	LocationRole *domain.LocationRole
	Status       *domain.RecordStatus
}

const locationColumns = `id, workspace_id, parent_id, name, code, location_type, location_role, qr_token, rfid_epc, map_x::text, map_y::text, status, created_at, updated_at, version`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanLocation(s rowScanner) (domain.Location, error) {
	var loc domain.Location
	err := s.Scan(
		&loc.ID,
		&loc.WorkspaceID,
		&loc.ParentID,
		&loc.Name,
		&loc.Code,
		&loc.LocationType,
		&loc.LocationRole,
		&loc.QRToken,
		&loc.RFIDEPC,
		&loc.MapX,
		&loc.MapY,
		&loc.Status,
		&loc.CreatedAt,
		&loc.UpdatedAt,
		&loc.Version,
	)
	return loc, err
}

// ListLocations lists workspace locations matching filter, optionally paginated.
func (r *PostgresRepository) ListLocations(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	filter LocationFilter,
	paginate bool,
	limit, offset int,
) ([]domain.Location, int, error) {
	conds := []string{"workspace_id = $1"}
	args := []any{workspaceID}

	if filter.RootOnly {
		conds = append(conds, "parent_id IS NULL")
	} else if filter.ParentID != nil {
		args = append(args, *filter.ParentID)
		conds = append(conds, fmt.Sprintf("parent_id = $%d", len(args)))
	}
	if filter.LocationType != nil {
		args = append(args, string(*filter.LocationType))
		conds = append(conds, fmt.Sprintf("location_type = $%d", len(args)))
	}
	if filter.LocationRole != nil {
		args = append(args, string(*filter.LocationRole))
		conds = append(conds, fmt.Sprintf("location_role = $%d", len(args)))
	}
	if filter.Status != nil {
		args = append(args, string(*filter.Status))
		conds = append(conds, fmt.Sprintf("status = $%d", len(args)))
	}

	where := strings.Join(conds, " AND ")

	var total int
	if paginate {
		if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM magatzem.locations WHERE "+where, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}

	query := "SELECT " + locationColumns + " FROM magatzem.locations WHERE " + where + " ORDER BY lower(btrim(code)) ASC, id ASC"
	if paginate {
		args = append(args, limit, offset)
		query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var items []domain.Location
	for rows.Next() {
		loc, err := scanLocation(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, loc)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if items == nil {
		items = []domain.Location{}
	}
	if !paginate {
		total = len(items)
	}
	return items, total, nil
}

// LookupLocationByQRToken resolves an active location inside workspaceID by its qr_token.
func (r *PostgresRepository) LookupLocationByQRToken(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	qrToken string,
) (domain.Location, error) {
	row := q.QueryRow(ctx, `
		SELECT `+locationColumns+`
		FROM magatzem.locations
		WHERE workspace_id = $1 AND status = 'active' AND qr_token = $2
	`, workspaceID, qrToken)
	return scanLocation(row)
}

// LookupLocationByRFIDEPC resolves an active location inside workspaceID by locations.rfid_epc or active rfid_tags.
func (r *PostgresRepository) LookupLocationByRFIDEPC(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	rfidEpc string,
) (domain.Location, error) {
	row := q.QueryRow(ctx, `
		SELECT l.id, l.workspace_id, l.parent_id, l.name, l.code, l.location_type, l.location_role,
		       l.qr_token, l.rfid_epc, l.map_x::text, l.map_y::text, l.status, l.created_at, l.updated_at, l.version
		FROM magatzem.locations l
		WHERE l.workspace_id = $1
		  AND l.status = 'active'
		  AND (
		      (l.rfid_epc IS NOT NULL AND upper(btrim(l.rfid_epc)) = upper(btrim($2)))
		      OR EXISTS (
		          SELECT 1
		          FROM magatzem.rfid_tags t
		          WHERE t.workspace_id = l.workspace_id
		            AND t.location_id = l.id
		            AND t.target_type = 'location'
		            AND t.status = 'active'
		            AND upper(btrim(t.epc)) = upper(btrim($2))
		      )
		  )
		ORDER BY CASE WHEN l.rfid_epc IS NOT NULL AND upper(btrim(l.rfid_epc)) = upper(btrim($2)) THEN 0 ELSE 1 END, l.id ASC
		LIMIT 1
	`, workspaceID, rfidEpc)
	return scanLocation(row)
}

// LockLocationHierarchy acquires a workspace-scoped transaction advisory lock to serialize reparenting.
// Source: https://www.postgresql.org/docs/16/explicit-locking.html#ADVISORY-LOCKS
func (r *PostgresRepository) LockLocationHierarchy(ctx context.Context, q db.DBTX, workspaceID uuid.UUID) error {
	_, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mag_loc_tree'), hashtext($1::text))`, workspaceID.String())
	return err
}

// CheckLocationParentChain verifies that proposedParentID exists in workspaceID, does not create a cycle
// with targetID, and returns the combined depth (ancestors of proposedParentID + subtree height of targetID).
func (r *PostgresRepository) CheckLocationParentChain(
	ctx context.Context,
	q db.DBTX,
	workspaceID, proposedParentID, targetID uuid.UUID,
) (parentExists bool, createsCycle bool, totalDepth int, err error) {
	err = q.QueryRow(ctx, `
		WITH RECURSIVE ancestors AS (
			SELECT id, parent_id, 1 AS depth, ARRAY[id] AS path
			FROM magatzem.locations
			WHERE workspace_id = $1 AND id = $2
			UNION ALL
			SELECT l.id, l.parent_id, a.depth + 1, a.path || l.id
			FROM magatzem.locations l
			JOIN ancestors a ON l.workspace_id = $1 AND l.id = a.parent_id
			WHERE a.depth < 65 AND NOT (l.id = ANY(a.path))
		),
		descendants AS (
			SELECT id, 1 AS level, ARRAY[id] AS path
			FROM magatzem.locations
			WHERE workspace_id = $1 AND id = $3
			UNION ALL
			SELECT l.id, d.level + 1, d.path || l.id
			FROM magatzem.locations l
			JOIN descendants d ON l.workspace_id = $1 AND l.parent_id = d.id
			WHERE d.level < 65 AND NOT (l.id = ANY(d.path))
		)
		SELECT
			EXISTS (SELECT 1 FROM ancestors WHERE depth = 1),
			EXISTS (SELECT 1 FROM ancestors WHERE id = $3),
			COALESCE((SELECT MAX(depth) FROM ancestors), 0) + COALESCE((SELECT MAX(level) FROM descendants), 1)
	`, workspaceID, proposedParentID, targetID).Scan(&parentExists, &createsCycle, &totalDepth)
	return parentExists, createsCycle, totalDepth, err
}

// GetLocationForUpdate locks and returns a location inside workspaceID.
func (r *PostgresRepository) GetLocationForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, locationID uuid.UUID,
) (domain.Location, error) {
	row := q.QueryRow(ctx, `
		SELECT `+locationColumns+`
		FROM magatzem.locations
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, locationID)
	return scanLocation(row)
}

// InsertLocation inserts a validated location inside the caller's transaction.
func (r *PostgresRepository) InsertLocation(
	ctx context.Context,
	q db.DBTX,
	loc domain.Location,
	now time.Time,
) (domain.Location, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.locations (
			id, workspace_id, parent_id, name, code, location_type, location_role,
			qr_token, rfid_epc, map_x, map_y, status, created_at, updated_at, version
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::numeric(8,2), $11::numeric(8,2), $12, $13, $13, 1)
		RETURNING `+locationColumns,
		loc.ID, loc.WorkspaceID, loc.ParentID, loc.Name, loc.Code, string(loc.LocationType), string(loc.LocationRole),
		loc.QRToken, loc.RFIDEPC, loc.MapX, loc.MapY, string(loc.Status), now,
	)
	created, err := scanLocation(row)
	if err != nil {
		return domain.Location{}, classifyPgError(err)
	}
	return created, nil
}

// UpdateLocation updates a locked location row, incrementing version and advancing updated_at.
func (r *PostgresRepository) UpdateLocation(
	ctx context.Context,
	q db.DBTX,
	loc domain.Location,
	now time.Time,
) (domain.Location, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.locations
		SET parent_id = $3,
		    name = $4,
		    code = $5,
		    location_type = $6,
		    location_role = $7,
		    qr_token = $8,
		    rfid_epc = $9,
		    map_x = $10::numeric(8,2),
		    map_y = $11::numeric(8,2),
		    status = $12,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $13::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+locationColumns,
		loc.WorkspaceID, loc.ID, loc.ParentID, loc.Name, loc.Code, string(loc.LocationType), string(loc.LocationRole),
		loc.QRToken, loc.RFIDEPC, loc.MapX, loc.MapY, string(loc.Status), now,
	)
	updated, err := scanLocation(row)
	if err != nil {
		return domain.Location{}, classifyPgError(err)
	}
	return updated, nil
}
