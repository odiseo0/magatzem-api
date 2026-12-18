-- Migration 0007: Phase 2 Kardex multi-tag idempotency index and escalated sync conflict resolution state.
-- Source: https://www.postgresql.org/docs/16/sql-createindex.html

-- 1. Include rfid_tag_id in uq_mag_mov_op_sub so a single RFID scan_session operation_id can record
-- distinct movements for multiple physical tags of the same item and location without colliding.
DROP INDEX IF EXISTS magatzem.uq_mag_mov_op_sub;
CREATE UNIQUE INDEX uq_mag_mov_op_sub
    ON magatzem.inventory_movements (
        workspace_id,
        operation_id,
        item_id,
        location_id,
        movement_kind,
        COALESCE(batch_id, '00000000-0000-0000-0000-000000000000'::uuid),
        COALESCE(rfid_tag_id, '00000000-0000-0000-0000-000000000000'::uuid)
    )
    WHERE operation_id IS NOT NULL;

-- 2. Add online-only conflict resolution tracking columns and partial unresolved index on sync_operation_receipts.
ALTER TABLE magatzem.sync_operation_receipts
    ADD COLUMN IF NOT EXISTS resolved_at timestamptz NULL,
    ADD COLUMN IF NOT EXISTS resolution_kind text NULL,
    ADD COLUMN IF NOT EXISTS resolution_note text NULL,
    ADD COLUMN IF NOT EXISTS resolved_by_user_id uuid NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS replacement_operation_id uuid NULL;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ck_mag_sor_res_at') THEN
        ALTER TABLE magatzem.sync_operation_receipts
            ADD CONSTRAINT ck_mag_sor_res_at CHECK (resolved_at IS NULL OR isfinite(resolved_at));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ck_mag_sor_res_kind') THEN
        ALTER TABLE magatzem.sync_operation_receipts
            ADD CONSTRAINT ck_mag_sor_res_kind CHECK (resolution_kind IS NULL OR resolution_kind IN ('retry', 'discard'));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ck_mag_sor_res_note') THEN
        ALTER TABLE magatzem.sync_operation_receipts
            ADD CONSTRAINT ck_mag_sor_res_note CHECK (resolution_note IS NULL OR btrim(resolution_note) <> '');
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ck_mag_sor_repl_v7') THEN
        ALTER TABLE magatzem.sync_operation_receipts
            ADD CONSTRAINT ck_mag_sor_repl_v7 CHECK (replacement_operation_id IS NULL OR magatzem.is_uuidv7(replacement_operation_id));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ck_mag_sor_res_pair') THEN
        ALTER TABLE magatzem.sync_operation_receipts
            ADD CONSTRAINT ck_mag_sor_res_pair CHECK (
                (resolved_at IS NULL AND resolution_kind IS NULL AND resolved_by_user_id IS NULL)
                OR (resolved_at IS NOT NULL AND resolution_kind IS NOT NULL AND resolved_by_user_id IS NOT NULL)
            );
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'ck_mag_sor_res_status') THEN
        ALTER TABLE magatzem.sync_operation_receipts
            ADD CONSTRAINT ck_mag_sor_res_status CHECK (resolved_at IS NULL OR status IN ('conflict', 'rejected'));
    END IF;
END
$$;

CREATE INDEX IF NOT EXISTS ix_mag_sor_unresolved
    ON magatzem.sync_operation_receipts (workspace_id, created_at DESC)
    WHERE status IN ('conflict', 'rejected') AND resolved_at IS NULL;
