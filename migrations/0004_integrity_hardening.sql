-- Migration 0004: Composite item/location FKs, Kardex sign/transfer checks,
-- normalized EPC/UOM uniqueness, mandatory quarantine reason, scan count bounds,
-- and append-only runtime privileges on audit_events and sync_change_log.

-- 1. Composite uniqueness keys enabling item- and location-bound foreign keys.
ALTER TABLE magatzem.item_uoms
    ADD CONSTRAINT uq_mag_uoms_ws_item_id UNIQUE (workspace_id, item_id, id);

ALTER TABLE magatzem.batches
    ADD CONSTRAINT uq_mag_batches_ws_item_id UNIQUE (workspace_id, item_id, id),
    ADD CONSTRAINT uq_mag_batches_ws_item_loc_id UNIQUE (workspace_id, item_id, location_id, id);

-- 2. Bind rfid_tags item_uom_id and batch_id to the same item_id.
ALTER TABLE magatzem.rfid_tags
    DROP CONSTRAINT fk_mag_rfid_uom,
    DROP CONSTRAINT fk_mag_rfid_batch,
    ADD CONSTRAINT fk_mag_rfid_uom FOREIGN KEY (workspace_id, item_id, item_uom_id)
        REFERENCES magatzem.item_uoms(workspace_id, item_id, id) ON DELETE RESTRICT,
    ADD CONSTRAINT fk_mag_rfid_batch FOREIGN KEY (workspace_id, item_id, batch_id)
        REFERENCES magatzem.batches(workspace_id, item_id, id) ON DELETE RESTRICT;

-- 3. Bind inventory_movements.batch_id to (item_id, location_id) and enforce sign & transfer rules.
ALTER TABLE magatzem.inventory_movements
    DROP CONSTRAINT fk_mag_mov_batch,
    DROP CONSTRAINT ck_mag_mov_delta,
    ADD CONSTRAINT fk_mag_mov_batch FOREIGN KEY (workspace_id, item_id, location_id, batch_id)
        REFERENCES magatzem.batches(workspace_id, item_id, location_id, id) ON DELETE RESTRICT,
    ADD CONSTRAINT ck_mag_mov_delta CHECK (
        (movement_kind = 'asset_status_change' AND qty_delta = 0)
        OR (movement_kind IN ('purchase_in', 'return_in', 'transfer_in') AND qty_delta > 0)
        OR (movement_kind IN ('usage_out', 'sale_out', 'transfer_out', 'waste_expired', 'waste_damaged', 'shrinkage') AND qty_delta < 0)
        OR (movement_kind = 'cycle_count_adjustment' AND qty_delta <> 0)
    ),
    ADD CONSTRAINT ck_mag_mov_transfer_loc CHECK (
        (movement_kind IN ('transfer_out', 'transfer_in') AND target_location_id IS NOT NULL AND target_location_id <> location_id)
        OR (movement_kind NOT IN ('transfer_out', 'transfer_in') AND target_location_id IS NULL)
    );

-- 4. Case- and whitespace-normalized uniqueness for location RFID EPC, UOM codes, and scan events.
DROP INDEX IF EXISTS magatzem.uq_mag_loc_rfid_epc;
CREATE UNIQUE INDEX uq_mag_loc_rfid_epc
    ON magatzem.locations (workspace_id, upper(btrim(rfid_epc)))
    WHERE rfid_epc IS NOT NULL;

ALTER TABLE magatzem.item_uoms
    DROP CONSTRAINT IF EXISTS uq_mag_uoms_item_code;
CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_uoms_item_code
    ON magatzem.item_uoms (workspace_id, item_id, lower(btrim(uom_code)));

ALTER TABLE magatzem.external_scan_events
    DROP CONSTRAINT IF EXISTS uq_mag_ese_sess_epc;
CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_ese_sess_epc
    ON magatzem.external_scan_events (workspace_id, session_id, upper(btrim(epc)));

-- 5. Mandatory quarantine reason on batches and count bounds on external_scan_sessions.
ALTER TABLE magatzem.batches
    ADD CONSTRAINT ck_mag_batches_quar_reason CHECK (
        status <> 'quarantined' OR quarantine_reason IS NOT NULL
    );

ALTER TABLE magatzem.external_scan_sessions
    ADD CONSTRAINT ck_mag_ess_counts CHECK (
        deduplicated_count <= raw_tag_count
        AND unknown_tag_count <= deduplicated_count
    );

-- 6. Restrict magatzem_runtime to append-only privileges on audit_events and sync_change_log.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'magatzem_runtime') THEN
        REVOKE UPDATE, DELETE, TRUNCATE ON magatzem.audit_events FROM magatzem_runtime;
        GRANT SELECT, INSERT ON magatzem.audit_events TO magatzem_runtime;
        REVOKE UPDATE, DELETE, TRUNCATE ON magatzem.sync_change_log FROM magatzem_runtime;
        GRANT SELECT, INSERT ON magatzem.sync_change_log TO magatzem_runtime;
        GRANT EXECUTE ON FUNCTION magatzem.is_uuidv7(uuid) TO magatzem_runtime;
    END IF;
EXCEPTION
    WHEN insufficient_privilege THEN
        RAISE NOTICE 'skipping hardened grants on magatzem_runtime due to insufficient privileges';
END
$$;
