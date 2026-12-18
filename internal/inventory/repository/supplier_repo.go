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

// SupplierFilter scopes supplier queries inside a workspace.
type SupplierFilter struct {
	Status *domain.RecordStatus
	Query  string
}

const supplierColumns = `id, workspace_id, name, phone_code, phone, email, avg_lead_time_days, notes, status, created_at, updated_at, version`

func scanSupplier(s rowScanner) (domain.Supplier, error) {
	var sup domain.Supplier
	err := s.Scan(
		&sup.ID,
		&sup.WorkspaceID,
		&sup.Name,
		&sup.PhoneCode,
		&sup.Phone,
		&sup.Email,
		&sup.AvgLeadTimeDays,
		&sup.Notes,
		&sup.Status,
		&sup.CreatedAt,
		&sup.UpdatedAt,
		&sup.Version,
	)
	return sup, err
}

// ListSuppliers returns paginated suppliers matching filter within workspaceID.
func (r *PostgresRepository) ListSuppliers(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	filter SupplierFilter,
	limit, offset int,
) ([]domain.Supplier, int, error) {
	conds := []string{"workspace_id = $1"}
	args := []any{workspaceID}

	if filter.Status != nil {
		args = append(args, string(*filter.Status))
		conds = append(conds, fmt.Sprintf("status = $%d", len(args)))
	}
	if filter.Query != "" {
		args = append(args, escapeILIKEPattern(filter.Query))
		conds = append(conds, fmt.Sprintf(`name ILIKE $%d ESCAPE '\'`, len(args)))
	}

	where := strings.Join(conds, " AND ")

	var total int
	if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM magatzem.suppliers WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, limit, offset)
	query := fmt.Sprintf(
		"SELECT "+supplierColumns+" FROM magatzem.suppliers WHERE "+where+" ORDER BY lower(btrim(name)) ASC, id ASC LIMIT $%d OFFSET $%d",
		len(args)-1, len(args),
	)

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var items []domain.Supplier
	for rows.Next() {
		sup, err := scanSupplier(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, sup)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if items == nil {
		items = []domain.Supplier{}
	}
	return items, total, nil
}

// GetSupplierForUpdate locks and returns a supplier inside workspaceID.
func (r *PostgresRepository) GetSupplierForUpdate(
	ctx context.Context,
	q db.DBTX,
	workspaceID, supplierID uuid.UUID,
) (domain.Supplier, error) {
	row := q.QueryRow(ctx, `
		SELECT `+supplierColumns+`
		FROM magatzem.suppliers
		WHERE workspace_id = $1 AND id = $2
		FOR UPDATE
	`, workspaceID, supplierID)
	return scanSupplier(row)
}

// InsertSupplier inserts a validated supplier inside the caller's transaction.
func (r *PostgresRepository) InsertSupplier(
	ctx context.Context,
	q db.DBTX,
	sup domain.Supplier,
	now time.Time,
) (domain.Supplier, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO magatzem.suppliers (
			id, workspace_id, name, phone_code, phone, email, avg_lead_time_days, notes, status, created_at, updated_at, version
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, 1)
		RETURNING `+supplierColumns,
		sup.ID, sup.WorkspaceID, sup.Name, sup.PhoneCode, sup.Phone, sup.Email,
		sup.AvgLeadTimeDays, sup.Notes, string(sup.Status), now,
	)
	created, err := scanSupplier(row)
	if err != nil {
		return domain.Supplier{}, classifyPgError(err)
	}
	return created, nil
}

// UpdateSupplier updates a locked supplier row, incrementing version and advancing updated_at.
func (r *PostgresRepository) UpdateSupplier(
	ctx context.Context,
	q db.DBTX,
	sup domain.Supplier,
	now time.Time,
) (domain.Supplier, error) {
	row := q.QueryRow(ctx, `
		UPDATE magatzem.suppliers
		SET name = $3,
		    phone_code = $4,
		    phone = $5,
		    email = $6,
		    avg_lead_time_days = $7,
		    notes = $8,
		    status = $9,
		    version = version + 1,
		    updated_at = GREATEST(updated_at, $10::timestamptz)
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+supplierColumns,
		sup.WorkspaceID, sup.ID, sup.Name, sup.PhoneCode, sup.Phone, sup.Email,
		sup.AvgLeadTimeDays, sup.Notes, string(sup.Status), now,
	)
	updated, err := scanSupplier(row)
	if err != nil {
		return domain.Supplier{}, classifyPgError(err)
	}
	return updated, nil
}
