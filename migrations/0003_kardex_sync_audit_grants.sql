-- Migration 0003: Append-only immutable Kardex, sync change log/receipts, audit log, and magatzem_runtime grants.
-- Source: https://www.postgresql.org/docs/16/plpgsql-trigger.html

CREATE TABLE IF NOT EXISTS magatzem.inventory_movements (
    id                   uuid PRIMARY KEY CONSTRAINT ck_mag_mov_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id         uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    item_id              uuid NOT NULL,
    location_id          uuid NOT NULL,
    target_location_id   uuid NULL,
    batch_id             uuid NULL,
    rfid_tag_id          uuid NULL,
    restock_order_id     uuid NULL,
    cycle_count_id       uuid NULL,
    scan_session_id      uuid NULL,
    movement_kind        text NOT NULL CONSTRAINT ck_mag_mov_kind CHECK (
        movement_kind IN (
            'purchase_in', 'usage_out', 'sale_out', 'transfer_out', 'transfer_in',
            'cycle_count_adjustment', 'waste_expired', 'waste_damaged', 'shrinkage',
            'return_in', 'asset_status_change'
        )
    ),
    capture_method       text NOT NULL DEFAULT 'manual' CONSTRAINT ck_mag_mov_cap CHECK (
        capture_method IN ('manual', 'barcode', 'qr', 'rfid_uhf', 'rfid_nfc', 'external_api')
    ),
    qty_delta            integer NOT NULL CONSTRAINT ck_mag_mov_delta CHECK (
        (movement_kind = 'asset_status_change' AND qty_delta = 0)
        OR (movement_kind <> 'asset_status_change' AND qty_delta <> 0)
    ),
    qty_before           integer NOT NULL CONSTRAINT ck_mag_mov_before CHECK (qty_before >= 0),
    qty_after            integer NOT NULL CONSTRAINT ck_mag_mov_after CHECK (qty_after >= 0 AND qty_after = qty_before + qty_delta),
    unit_cost            numeric(12, 2) NULL CONSTRAINT ck_mag_mov_uc CHECK (unit_cost IS NULL OR unit_cost >= 0),
    unit_sale_price      numeric(12, 2) NULL CONSTRAINT ck_mag_mov_usp CHECK (unit_sale_price IS NULL OR unit_sale_price >= 0),
    currency             text NULL CONSTRAINT ck_mag_mov_curr CHECK (currency IS NULL OR currency ~ '^[A-Z]{3}$'),
    reason               text NULL CONSTRAINT ck_mag_mov_reason_ne CHECK (reason IS NULL OR btrim(reason) <> ''),
    actor_user_id        uuid NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    integration_token_id uuid NULL,
    operation_id         uuid NULL CONSTRAINT ck_mag_mov_op_v7 CHECK (operation_id IS NULL OR magatzem.is_uuidv7(operation_id)),
    occurred_at          timestamptz NOT NULL CONSTRAINT ck_mag_mov_occ CHECK (isfinite(occurred_at)),
    created_at           timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_mov_created CHECK (isfinite(created_at)),
    CONSTRAINT ck_mag_mov_money_curr CHECK (
        (unit_cost IS NULL AND unit_sale_price IS NULL AND currency IS NULL)
        OR ((unit_cost IS NOT NULL OR unit_sale_price IS NOT NULL) AND currency IS NOT NULL)
    ),
    CONSTRAINT ck_mag_mov_actor CHECK (actor_user_id IS NOT NULL OR integration_token_id IS NOT NULL),
    CONSTRAINT uq_mag_mov_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_mov_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_tloc FOREIGN KEY (workspace_id, target_location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_batch FOREIGN KEY (workspace_id, batch_id)
        REFERENCES magatzem.batches(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_rfid FOREIGN KEY (workspace_id, rfid_tag_id)
        REFERENCES magatzem.rfid_tags(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_ro FOREIGN KEY (workspace_id, restock_order_id)
        REFERENCES magatzem.restock_orders(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_cc FOREIGN KEY (workspace_id, cycle_count_id)
        REFERENCES magatzem.cycle_counts(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_sess FOREIGN KEY (workspace_id, scan_session_id)
        REFERENCES magatzem.external_scan_sessions(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_mov_itok FOREIGN KEY (workspace_id, integration_token_id)
        REFERENCES magatzem.integration_tokens(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_mov_item
    ON magatzem.inventory_movements (workspace_id, item_id, occurred_at DESC, id);

CREATE INDEX IF NOT EXISTS ix_mag_mov_analytics
    ON magatzem.inventory_movements (workspace_id, movement_kind, occurred_at DESC);

-- Coalesce batch_id so a single operation_id can record multi-batch FEFO splits without colliding.
CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_mov_op_sub
    ON magatzem.inventory_movements (
        workspace_id,
        operation_id,
        item_id,
        location_id,
        movement_kind,
        COALESCE(batch_id, '00000000-0000-0000-0000-000000000000'::uuid)
    )
    WHERE operation_id IS NOT NULL;

CREATE OR REPLACE FUNCTION magatzem.prevent_inventory_movements_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'magatzem.inventory_movements is append-only: % is forbidden', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$;

DROP TRIGGER IF EXISTS trg_mag_inv_mov_no_upd_del ON magatzem.inventory_movements;
CREATE TRIGGER trg_mag_inv_mov_no_upd_del
    BEFORE UPDATE OR DELETE ON magatzem.inventory_movements
    FOR EACH ROW
    EXECUTE FUNCTION magatzem.prevent_inventory_movements_mutation();

DROP TRIGGER IF EXISTS trg_mag_inv_mov_no_truncate ON magatzem.inventory_movements;
CREATE TRIGGER trg_mag_inv_mov_no_truncate
    BEFORE TRUNCATE ON magatzem.inventory_movements
    FOR EACH STATEMENT
    EXECUTE FUNCTION magatzem.prevent_inventory_movements_mutation();

CREATE TABLE IF NOT EXISTS magatzem.sync_change_log (
    seq          bigserial PRIMARY KEY,
    workspace_id uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    audience     text NOT NULL DEFAULT 'inventory' CONSTRAINT ck_mag_scl_aud CHECK (audience IN ('inventory', 'members')),
    entity_type  text NOT NULL CONSTRAINT ck_mag_scl_etype_ne CHECK (btrim(entity_type) <> ''),
    entity_id    uuid NOT NULL CONSTRAINT ck_mag_scl_eid_v7 CHECK (magatzem.is_uuidv7(entity_id)),
    change_kind  text NOT NULL CONSTRAINT ck_mag_scl_kind CHECK (change_kind IN ('upsert', 'delete')),
    payload_json jsonb NOT NULL,
    occurred_at  timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_scl_occ CHECK (isfinite(occurred_at))
);

CREATE INDEX IF NOT EXISTS ix_mag_sync_cursor
    ON magatzem.sync_change_log (workspace_id, audience, seq);

CREATE TABLE IF NOT EXISTS magatzem.sync_operation_receipts (
    workspace_id  uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    operation_id  uuid NOT NULL CONSTRAINT ck_mag_sor_op_v7 CHECK (magatzem.is_uuidv7(operation_id)),
    action        text NOT NULL CONSTRAINT ck_mag_sor_act_ne CHECK (btrim(action) <> ''),
    status        text NOT NULL CONSTRAINT ck_mag_sor_status CHECK (status IN ('applied', 'conflict', 'rejected')),
    error_code    text NULL,
    response_json jsonb NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_sor_created CHECK (isfinite(created_at)),
    CONSTRAINT pk_mag_sync_op_receipts PRIMARY KEY (workspace_id, operation_id)
);

CREATE TABLE IF NOT EXISTS magatzem.audit_events (
    id                   uuid PRIMARY KEY CONSTRAINT ck_mag_aud_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id         uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    actor_user_id        uuid NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    integration_token_id uuid NULL,
    event_type           text NOT NULL CONSTRAINT ck_mag_aud_evt_ne CHECK (btrim(event_type) <> ''),
    entity_type          text NOT NULL CONSTRAINT ck_mag_aud_ent_ne CHECK (btrim(entity_type) <> ''),
    entity_id            uuid NULL CONSTRAINT ck_mag_aud_eid_v7 CHECK (entity_id IS NULL OR magatzem.is_uuidv7(entity_id)),
    metadata_json        jsonb NOT NULL DEFAULT '{}'::jsonb CONSTRAINT ck_mag_aud_meta CHECK (jsonb_typeof(metadata_json) = 'object'),
    occurred_at          timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_aud_occ CHECK (isfinite(occurred_at)),
    CONSTRAINT fk_mag_aud_itok FOREIGN KEY (workspace_id, integration_token_id)
        REFERENCES magatzem.integration_tokens(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_audit_ws
    ON magatzem.audit_events (workspace_id, occurred_at DESC, id);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'magatzem_runtime') THEN
        GRANT USAGE ON SCHEMA magatzem TO magatzem_runtime;
        GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA magatzem TO magatzem_runtime;
        GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA magatzem TO magatzem_runtime;
        REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON magatzem.schema_migrations FROM magatzem_runtime;
        REVOKE UPDATE, DELETE, TRUNCATE ON magatzem.inventory_movements FROM magatzem_runtime;
        GRANT SELECT, INSERT ON magatzem.inventory_movements TO magatzem_runtime;
    END IF;
EXCEPTION
    WHEN insufficient_privilege THEN
        RAISE NOTICE 'skipping grants on magatzem_runtime due to insufficient privileges';
END
$$;
