package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
)

// PostgresRepository implements inventory persistence over a caller-supplied db.DBTX.
type PostgresRepository struct{}

// NewPostgresRepository creates an inventory PostgresRepository.
func NewPostgresRepository() *PostgresRepository {
	return &PostgresRepository{}
}

// AppendSyncChange records an inventory sync_change_log entry inside the caller's transaction.
func (r *PostgresRepository) AppendSyncChange(
	ctx context.Context,
	q db.DBTX,
	workspaceID uuid.UUID,
	audience, entityType string,
	entityID uuid.UUID,
	changeKind string,
	payload any,
	occurredAt time.Time,
) (int64, error) {
	rawPayload := []byte("{}")
	if payload != nil {
		var err error
		rawPayload, err = json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("marshal sync payload: %w", err)
		}
	}
	var seq int64
	err := q.QueryRow(ctx, `
		INSERT INTO magatzem.sync_change_log
			(workspace_id, audience, entity_type, entity_id, change_kind, payload_json, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
		RETURNING seq
	`, workspaceID, audience, entityType, entityID, changeKind, string(rawPayload), occurredAt).Scan(&seq)
	return seq, err
}

// classifyPgError maps PostgreSQL integrity SQLSTATE errors (23505, 23503) to domain errors.
// Source: https://pkg.go.dev/github.com/jackc/pgx/v5/pgconn#PgError
// Source: https://www.postgresql.org/docs/16/errcodes-appendix.html
func classifyPgError(err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case "23505":
		switch pgErr.ConstraintName {
		case "uq_mag_loc_code":
			return &domain.RuleError{Field: "code", Message: "A location with this code already exists in the workspace.", Unprocessable: true}
		case "uq_mag_loc_qr":
			return &domain.RuleError{Field: "qrToken", Message: "A location with this qrToken already exists in the workspace.", Unprocessable: true}
		case "uq_mag_loc_rfid_epc":
			return domain.ErrDuplicateEPC
		case "locations_pkey", "uq_mag_loc_ws_id":
			return &domain.RuleError{Field: "id", Message: "A location with this id already exists.", Unprocessable: true}
		case "uq_mag_sup_name":
			return &domain.RuleError{Field: "name", Message: "A supplier with this name already exists in the workspace.", Unprocessable: true}
		case "suppliers_pkey", "uq_mag_sup_ws_id":
			return &domain.RuleError{Field: "id", Message: "A supplier with this id already exists.", Unprocessable: true}
		}
	case "23503":
		if pgErr.ConstraintName == "fk_mag_loc_parent" {
			return &domain.RuleError{Field: "parentId", Message: "parentId does not exist in workspace.", Unprocessable: true}
		}
	}
	return err
}

func escapeILIKEPattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}
