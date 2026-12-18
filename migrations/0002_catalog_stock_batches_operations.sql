-- Migration 0002: Locations, suppliers, items, Multi-UOM, stock balances, FEFO batches, RFID tags, and operations.

CREATE TABLE IF NOT EXISTS magatzem.locations (
    id            uuid PRIMARY KEY CONSTRAINT ck_mag_loc_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id  uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    parent_id     uuid NULL CONSTRAINT ck_mag_loc_parent_ne CHECK (parent_id IS NULL OR parent_id <> id),
    name          text NOT NULL CONSTRAINT ck_mag_loc_name_ne CHECK (btrim(name) <> ''),
    code          text NOT NULL CONSTRAINT ck_mag_loc_code_ne CHECK (btrim(code) <> ''),
    location_type text NOT NULL CONSTRAINT ck_mag_loc_type CHECK (location_type IN ('warehouse', 'zone', 'aisle', 'rack', 'bin')),
    location_role text NOT NULL DEFAULT 'reserve' CONSTRAINT ck_mag_loc_role CHECK (location_role IN ('pick_face', 'reserve', 'dock', 'quarantine', 'transit')),
    qr_token      text NOT NULL CONSTRAINT ck_mag_loc_qr_ne CHECK (btrim(qr_token) <> ''),
    rfid_epc      text NULL CONSTRAINT ck_mag_loc_epc_ne CHECK (rfid_epc IS NULL OR btrim(rfid_epc) <> ''),
    map_x         numeric(8, 2) NULL,
    map_y         numeric(8, 2) NULL,
    status        text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_loc_status CHECK (status IN ('active', 'inactive')),
    created_at    timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_loc_created CHECK (isfinite(created_at)),
    updated_at    timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_loc_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version       integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_loc_ver CHECK (version >= 1),
    CONSTRAINT uq_mag_loc_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_loc_parent FOREIGN KEY (workspace_id, parent_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_loc_code
    ON magatzem.locations (workspace_id, lower(btrim(code)));

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_loc_qr
    ON magatzem.locations (workspace_id, qr_token);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_loc_rfid_epc
    ON magatzem.locations (workspace_id, rfid_epc)
    WHERE rfid_epc IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_mag_loc_parent
    ON magatzem.locations (workspace_id, parent_id, status);

CREATE TABLE IF NOT EXISTS magatzem.suppliers (
    id                 uuid PRIMARY KEY CONSTRAINT ck_mag_sup_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id       uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    name               text NOT NULL CONSTRAINT ck_mag_sup_name_ne CHECK (btrim(name) <> ''),
    phone_code         text NULL,
    phone              text NULL CONSTRAINT ck_mag_sup_phone_ne CHECK (phone IS NULL OR btrim(phone) <> ''),
    email              text NULL CONSTRAINT ck_mag_sup_email_ne CHECK (email IS NULL OR btrim(email) <> ''),
    avg_lead_time_days integer NULL CONSTRAINT ck_mag_sup_lead CHECK (avg_lead_time_days IS NULL OR avg_lead_time_days >= 0),
    notes              text NULL,
    status             text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_sup_status CHECK (status IN ('active', 'inactive')),
    created_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_sup_created CHECK (isfinite(created_at)),
    updated_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_sup_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version            integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_sup_ver CHECK (version >= 1),
    CONSTRAINT uq_mag_sup_ws_id UNIQUE (workspace_id, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_sup_name
    ON magatzem.suppliers (workspace_id, lower(btrim(name)));

CREATE TABLE IF NOT EXISTS magatzem.items (
    id                    uuid PRIMARY KEY CONSTRAINT ck_mag_items_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id          uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    sku                   text NULL CONSTRAINT ck_mag_items_sku_ne CHECK (sku IS NULL OR btrim(sku) <> ''),
    barcode               text NULL CONSTRAINT ck_mag_items_bc_ne CHECK (barcode IS NULL OR btrim(barcode) <> ''),
    qr_token              text NOT NULL CONSTRAINT ck_mag_items_qr_ne CHECK (btrim(qr_token) <> ''),
    name                  text NOT NULL CONSTRAINT ck_mag_items_name_ne CHECK (btrim(name) <> ''),
    photo_media_id        uuid NULL,
    template_item_code    text NULL CONSTRAINT ck_mag_items_tpl_ne CHECK (template_item_code IS NULL OR btrim(template_item_code) <> ''),
    item_kind             text NOT NULL CONSTRAINT ck_mag_items_kind CHECK (item_kind IN ('consumable', 'expirable_consumable', 'reusable_asset')),
    category              text NOT NULL CONSTRAINT ck_mag_items_cat_ne CHECK (btrim(category) <> ''),
    custom_attributes     jsonb NOT NULL DEFAULT '{}'::jsonb CONSTRAINT ck_mag_items_attrs CHECK (jsonb_typeof(custom_attributes) = 'object'),
    base_unit             text NOT NULL CONSTRAINT ck_mag_items_unit CHECK (base_unit IN ('unit', 'box', 'pack', 'bottle', 'roll', 'set', 'kit', 'tray')),
    pack_size_note        text NULL,
    min_stock             integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_items_min CHECK (min_stock >= 0),
    par_level             integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_items_par CHECK (par_level >= min_stock),
    safety_stock_days     integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_items_ssd CHECK (safety_stock_days >= 0),
    ordering_cost         numeric(12, 2) NULL CONSTRAINT ck_mag_items_oc CHECK (ordering_cost IS NULL OR ordering_cost >= 0),
    holding_cost_annual   numeric(12, 2) NULL CONSTRAINT ck_mag_items_hc CHECK (holding_cost_annual IS NULL OR holding_cost_annual > 0),
    preferred_supplier_id uuid NULL,
    default_location_id   uuid NULL,
    asset_status          text NULL,
    maintenance_notes     text NULL CONSTRAINT ck_mag_items_mnotes CHECK (maintenance_notes IS NULL OR item_kind = 'reusable_asset'),
    next_maintenance_date date NULL CONSTRAINT ck_mag_items_mdate CHECK (next_maintenance_date IS NULL OR (item_kind = 'reusable_asset' AND isfinite(next_maintenance_date))),
    last_unit_cost        numeric(12, 2) NULL CONSTRAINT ck_mag_items_luc CHECK (last_unit_cost IS NULL OR last_unit_cost >= 0),
    last_sale_price       numeric(12, 2) NULL CONSTRAINT ck_mag_items_lsp CHECK (last_sale_price IS NULL OR last_sale_price >= 0),
    currency              text NULL CONSTRAINT ck_mag_items_curr CHECK (currency IS NULL OR currency ~ '^[A-Z]{3}$'),
    notes                 text NULL,
    status                text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_items_status CHECK (status IN ('active', 'inactive')),
    created_at            timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_items_created CHECK (isfinite(created_at)),
    updated_at            timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_items_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version               integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_items_ver CHECK (version >= 1),
    CONSTRAINT ck_mag_items_asset_status CHECK (
        (item_kind = 'reusable_asset' AND asset_status IN ('operational', 'maintenance', 'damaged', 'retired', 'in_sterilization'))
        OR (item_kind <> 'reusable_asset' AND asset_status IS NULL)
    ),
    CONSTRAINT ck_mag_items_money_curr CHECK (
        (
            last_unit_cost IS NULL
            AND last_sale_price IS NULL
            AND ordering_cost IS NULL
            AND holding_cost_annual IS NULL
            AND currency IS NULL
        )
        OR (
            (
                last_unit_cost IS NOT NULL
                OR last_sale_price IS NOT NULL
                OR ordering_cost IS NOT NULL
                OR holding_cost_annual IS NOT NULL
            )
            AND currency IS NOT NULL
        )
    ),
    CONSTRAINT uq_mag_items_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_items_photo FOREIGN KEY (workspace_id, photo_media_id)
        REFERENCES magatzem.media_assets(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_items_sup FOREIGN KEY (workspace_id, preferred_supplier_id)
        REFERENCES magatzem.suppliers(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_items_loc FOREIGN KEY (workspace_id, default_location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_items_qr
    ON magatzem.items (workspace_id, qr_token);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_items_sku
    ON magatzem.items (workspace_id, lower(btrim(sku)))
    WHERE sku IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_items_barcode
    ON magatzem.items (workspace_id, barcode)
    WHERE barcode IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_items_tpl
    ON magatzem.items (workspace_id, template_item_code)
    WHERE template_item_code IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_mag_items_status
    ON magatzem.items (workspace_id, status, item_kind);

CREATE TABLE IF NOT EXISTS magatzem.item_uoms (
    id             uuid PRIMARY KEY CONSTRAINT ck_mag_uoms_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id   uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    item_id        uuid NOT NULL,
    uom_code       text NOT NULL CONSTRAINT ck_mag_uoms_code_ne CHECK (btrim(uom_code) <> ''),
    uom_label      text NOT NULL CONSTRAINT ck_mag_uoms_label_ne CHECK (btrim(uom_label) <> ''),
    factor_to_base integer NOT NULL CONSTRAINT ck_mag_uoms_factor CHECK (factor_to_base > 0),
    barcode        text NULL CONSTRAINT ck_mag_uoms_bc_ne CHECK (barcode IS NULL OR btrim(barcode) <> ''),
    usage_role     text NOT NULL CONSTRAINT ck_mag_uoms_role CHECK (usage_role IN ('purchase', 'storage', 'dispatch')),
    created_at     timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_uoms_created CHECK (isfinite(created_at)),
    updated_at     timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_uoms_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version        integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_uoms_ver CHECK (version >= 1),
    CONSTRAINT uq_mag_uoms_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_uoms_item_code UNIQUE (workspace_id, item_id, uom_code),
    CONSTRAINT fk_mag_uoms_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_item_uoms_barcode
    ON magatzem.item_uoms (workspace_id, barcode)
    WHERE barcode IS NOT NULL;

CREATE TABLE IF NOT EXISTS magatzem.stock_balances (
    workspace_id uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    item_id      uuid NOT NULL,
    location_id  uuid NOT NULL,
    qty_on_hand  integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_bal_qty CHECK (qty_on_hand >= 0),
    updated_at   timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_bal_updated CHECK (isfinite(updated_at)),
    CONSTRAINT pk_mag_stock_balances PRIMARY KEY (workspace_id, item_id, location_id),
    CONSTRAINT fk_mag_bal_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_bal_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_bal_location
    ON magatzem.stock_balances (workspace_id, location_id, item_id);

CREATE TABLE IF NOT EXISTS magatzem.batches (
    id                uuid PRIMARY KEY CONSTRAINT ck_mag_batches_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id      uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    item_id           uuid NOT NULL,
    location_id       uuid NOT NULL,
    batch_code        text NOT NULL CONSTRAINT ck_mag_batches_code_ne CHECK (btrim(batch_code) <> ''),
    expires_at        date NOT NULL CONSTRAINT ck_mag_batches_exp CHECK (isfinite(expires_at)),
    qty_remaining     integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_batches_qty CHECK (qty_remaining >= 0),
    status            text NOT NULL DEFAULT 'active',
    quarantine_reason text NULL CONSTRAINT ck_mag_batches_qreason CHECK (quarantine_reason IS NULL OR btrim(quarantine_reason) <> ''),
    created_at        timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_batches_created CHECK (isfinite(created_at)),
    updated_at        timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_batches_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version           integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_batches_ver CHECK (version >= 1),
    CONSTRAINT ck_mag_batches_status_qty CHECK (
        (status = 'depleted' AND qty_remaining = 0)
        OR (status = 'active' AND qty_remaining > 0)
        OR status = 'quarantined'
    ),
    CONSTRAINT uq_mag_batches_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_batches_natural UNIQUE (workspace_id, item_id, location_id, batch_code, expires_at),
    CONSTRAINT fk_mag_batches_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_batches_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_batches_fefo
    ON magatzem.batches (workspace_id, item_id, status, expires_at, id);

CREATE TABLE IF NOT EXISTS magatzem.rfid_tags (
    id           uuid PRIMARY KEY CONSTRAINT ck_mag_rfid_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    epc          text NOT NULL CONSTRAINT ck_mag_rfid_epc_ne CHECK (btrim(epc) <> ''),
    tid          text NULL CONSTRAINT ck_mag_rfid_tid_ne CHECK (tid IS NULL OR btrim(tid) <> ''),
    tag_type     text NOT NULL CONSTRAINT ck_mag_rfid_type CHECK (tag_type IN ('uhf', 'nfc')),
    target_type  text NOT NULL CONSTRAINT ck_mag_rfid_target_type CHECK (target_type IN ('item_unit', 'item_uom_pack', 'batch', 'reusable_asset', 'location')),
    item_id      uuid NULL,
    item_uom_id  uuid NULL,
    batch_id     uuid NULL,
    location_id  uuid NULL,
    status       text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_rfid_status CHECK (status IN ('active', 'dispatched', 'detached', 'damaged', 'lost')),
    assigned_at  timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_rfid_assigned CHECK (isfinite(assigned_at)),
    last_seen_at timestamptz NULL CONSTRAINT ck_mag_rfid_seen CHECK (last_seen_at IS NULL OR isfinite(last_seen_at)),
    created_at   timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_rfid_created CHECK (isfinite(created_at)),
    updated_at   timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_rfid_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version      integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_rfid_ver CHECK (version >= 1),
    CONSTRAINT ck_mag_rfid_target CHECK (
        (target_type IN ('item_unit', 'reusable_asset') AND item_id IS NOT NULL AND batch_id IS NULL AND item_uom_id IS NULL)
        OR (target_type = 'item_uom_pack' AND item_id IS NOT NULL AND item_uom_id IS NOT NULL AND batch_id IS NULL)
        OR (target_type = 'batch' AND item_id IS NOT NULL AND batch_id IS NOT NULL AND item_uom_id IS NULL)
        OR (target_type = 'location' AND location_id IS NOT NULL AND item_id IS NULL AND item_uom_id IS NULL AND batch_id IS NULL)
    ),
    CONSTRAINT uq_mag_rfid_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_rfid_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_rfid_uom FOREIGN KEY (workspace_id, item_uom_id)
        REFERENCES magatzem.item_uoms(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_rfid_batch FOREIGN KEY (workspace_id, batch_id)
        REFERENCES magatzem.batches(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_rfid_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_rfid_epc
    ON magatzem.rfid_tags (workspace_id, upper(btrim(epc)));

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_rfid_tid
    ON magatzem.rfid_tags (workspace_id, upper(btrim(tid)))
    WHERE tid IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_mag_rfid_item
    ON magatzem.rfid_tags (workspace_id, item_id, status);

CREATE TABLE IF NOT EXISTS magatzem.restock_orders (
    id                 uuid PRIMARY KEY CONSTRAINT ck_mag_ro_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id       uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    supplier_id        uuid NULL,
    status             text NOT NULL DEFAULT 'draft' CONSTRAINT ck_mag_ro_status CHECK (status IN ('draft', 'sent', 'receiving', 'received', 'cancelled')),
    blind_receiving    boolean NOT NULL DEFAULT true,
    notes              text NULL,
    ordered_at         timestamptz NULL CONSTRAINT ck_mag_ro_ordered CHECK (ordered_at IS NULL OR isfinite(ordered_at)),
    received_at        timestamptz NULL CONSTRAINT ck_mag_ro_received CHECK (received_at IS NULL OR isfinite(received_at)),
    created_by_user_id uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    created_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ro_created CHECK (isfinite(created_at)),
    updated_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ro_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version            integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_ro_ver CHECK (version >= 1),
    CONSTRAINT uq_mag_ro_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_ro_sup FOREIGN KEY (workspace_id, supplier_id)
        REFERENCES magatzem.suppliers(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_orders_status
    ON magatzem.restock_orders (workspace_id, status, created_at DESC, id);

CREATE TABLE IF NOT EXISTS magatzem.restock_order_items (
    id                      uuid PRIMARY KEY CONSTRAINT ck_mag_roi_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id            uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    order_id                uuid NOT NULL,
    item_id                 uuid NOT NULL,
    destination_location_id uuid NULL,
    requested_qty           integer NOT NULL CONSTRAINT ck_mag_roi_req CHECK (requested_qty > 0),
    counted_qty             integer NULL CONSTRAINT ck_mag_roi_counted CHECK (counted_qty IS NULL OR counted_qty >= 0),
    received_qty            integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_roi_recv CHECK (received_qty >= 0),
    discrepancy_qty         integer NULL,
    unit_cost               numeric(12, 2) NULL CONSTRAINT ck_mag_roi_cost CHECK (unit_cost IS NULL OR unit_cost >= 0),
    currency                text NULL CONSTRAINT ck_mag_roi_curr CHECK (currency IS NULL OR currency ~ '^[A-Z]{3}$'),
    batch_code              text NULL CONSTRAINT ck_mag_roi_bcode CHECK (batch_code IS NULL OR btrim(batch_code) <> ''),
    expires_at              date NULL CONSTRAINT ck_mag_roi_exp CHECK (expires_at IS NULL OR isfinite(expires_at)),
    CONSTRAINT ck_mag_roi_money_curr CHECK ((unit_cost IS NULL AND currency IS NULL) OR (unit_cost IS NOT NULL AND currency IS NOT NULL)),
    CONSTRAINT uq_mag_roi_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_roi_order_item UNIQUE (order_id, item_id),
    CONSTRAINT fk_mag_roi_order FOREIGN KEY (workspace_id, order_id)
        REFERENCES magatzem.restock_orders(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_roi_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_roi_loc FOREIGN KEY (workspace_id, destination_location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE TABLE IF NOT EXISTS magatzem.cycle_counts (
    id                 uuid PRIMARY KEY CONSTRAINT ck_mag_cc_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id       uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    location_id        uuid NULL,
    abc_scope          text NOT NULL DEFAULT 'all' CONSTRAINT ck_mag_cc_abc CHECK (abc_scope IN ('all', 'A', 'B', 'C')),
    status             text NOT NULL DEFAULT 'in_progress' CONSTRAINT ck_mag_cc_status CHECK (status IN ('in_progress', 'completed', 'cancelled')),
    started_by_user_id uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    completed_at       timestamptz NULL CONSTRAINT ck_mag_cc_comp CHECK (completed_at IS NULL OR isfinite(completed_at)),
    created_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_cc_created CHECK (isfinite(created_at)),
    updated_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_cc_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version            integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_cc_ver CHECK (version >= 1),
    CONSTRAINT uq_mag_cc_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_cc_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE TABLE IF NOT EXISTS magatzem.cycle_count_lines (
    id                   uuid PRIMARY KEY CONSTRAINT ck_mag_ccl_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id         uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    cycle_count_id       uuid NOT NULL,
    item_id              uuid NOT NULL,
    location_id          uuid NOT NULL,
    system_qty_snapshot  integer NOT NULL CONSTRAINT ck_mag_ccl_sys CHECK (system_qty_snapshot >= 0),
    counted_qty          integer NOT NULL CONSTRAINT ck_mag_ccl_cnt CHECK (counted_qty >= 0),
    delta                integer NOT NULL,
    resolution           text NOT NULL CONSTRAINT ck_mag_ccl_res CHECK (resolution IN ('unchanged', 'adjusted', 'pending_batch_intake', 'incident')),
    CONSTRAINT ck_mag_ccl_delta CHECK (delta = counted_qty - system_qty_snapshot),
    CONSTRAINT uq_mag_ccl_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_ccl_line UNIQUE (cycle_count_id, item_id, location_id),
    CONSTRAINT fk_mag_ccl_cc FOREIGN KEY (workspace_id, cycle_count_id)
        REFERENCES magatzem.cycle_counts(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_ccl_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_ccl_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT
);

CREATE TABLE IF NOT EXISTS magatzem.external_scan_sessions (
    id                   uuid PRIMARY KEY CONSTRAINT ck_mag_ess_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id         uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    source_app           text NOT NULL CONSTRAINT ck_mag_ess_app_ne CHECK (btrim(source_app) <> ''),
    reader_id            text NOT NULL CONSTRAINT ck_mag_ess_rdr_ne CHECK (btrim(reader_id) <> ''),
    antenna_id           text NULL,
    capture_method       text NOT NULL CONSTRAINT ck_mag_ess_cap CHECK (capture_method IN ('rfid_uhf', 'rfid_nfc', 'barcode', 'qr', 'external_api')),
    direction            text NOT NULL CONSTRAINT ck_mag_ess_dir CHECK (direction IN ('in', 'out', 'transfer', 'cycle_count')),
    location_id          uuid NOT NULL,
    target_location_id   uuid NULL,
    raw_tag_count        integer NOT NULL CONSTRAINT ck_mag_ess_raw CHECK (raw_tag_count >= 0),
    deduplicated_count   integer NOT NULL CONSTRAINT ck_mag_ess_dedup CHECK (deduplicated_count >= 0),
    unknown_tag_count    integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_ess_unk CHECK (unknown_tag_count >= 0),
    status               text NOT NULL CONSTRAINT ck_mag_ess_status CHECK (status IN ('received', 'processed', 'partial_error')),
    integration_token_id uuid NULL,
    operation_id         uuid NOT NULL CONSTRAINT ck_mag_ess_op_v7 CHECK (magatzem.is_uuidv7(operation_id)),
    captured_at          timestamptz NOT NULL CONSTRAINT ck_mag_ess_cap_at CHECK (isfinite(captured_at)),
    processed_at         timestamptz NOT NULL CONSTRAINT ck_mag_ess_proc_at CHECK (isfinite(processed_at)),
    CONSTRAINT uq_mag_ess_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_ess_ws_op UNIQUE (workspace_id, operation_id),
    CONSTRAINT fk_mag_ess_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_ess_tloc FOREIGN KEY (workspace_id, target_location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_ess_itok FOREIGN KEY (workspace_id, integration_token_id)
        REFERENCES magatzem.integration_tokens(workspace_id, id) ON DELETE RESTRICT
);

CREATE TABLE IF NOT EXISTS magatzem.external_scan_events (
    id            uuid PRIMARY KEY CONSTRAINT ck_mag_ese_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id  uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    session_id    uuid NOT NULL,
    epc           text NOT NULL CONSTRAINT ck_mag_ese_epc_ne CHECK (btrim(epc) <> ''),
    tid           text NULL,
    rfid_tag_id   uuid NULL,
    rssi          smallint NULL,
    first_seen_at timestamptz NOT NULL CONSTRAINT ck_mag_ese_first CHECK (isfinite(first_seen_at)),
    last_seen_at  timestamptz NOT NULL CONSTRAINT ck_mag_ese_last CHECK (isfinite(last_seen_at) AND last_seen_at >= first_seen_at),
    read_count    integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_ese_reads CHECK (read_count >= 1),
    resolution    text NOT NULL CONSTRAINT ck_mag_ese_res CHECK (resolution IN ('applied', 'unknown_tag', 'rejected')),
    error_code    text NULL,
    CONSTRAINT uq_mag_ese_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_ese_sess_epc UNIQUE (session_id, epc),
    CONSTRAINT fk_mag_ese_sess FOREIGN KEY (workspace_id, session_id)
        REFERENCES magatzem.external_scan_sessions(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_ese_tag FOREIGN KEY (workspace_id, rfid_tag_id)
        REFERENCES magatzem.rfid_tags(workspace_id, id) ON DELETE RESTRICT
);

CREATE TABLE IF NOT EXISTS magatzem.incidents (
    id                  uuid PRIMARY KEY CONSTRAINT ck_mag_inc_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id        uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    incident_type       text NOT NULL CONSTRAINT ck_mag_inc_type CHECK (incident_type IN ('damaged', 'missing_barcode', 'unlisted_item', 'quantity_mismatch', 'expired', 'unknown_rfid_tag')),
    item_id             uuid NULL,
    location_id         uuid NULL,
    restock_order_id    uuid NULL,
    batch_id            uuid NULL,
    scan_session_id     uuid NULL,
    unknown_epc         text NULL,
    photo_media_id      uuid NULL,
    notes               text NULL,
    status              text NOT NULL DEFAULT 'open' CONSTRAINT ck_mag_inc_status CHECK (status IN ('open', 'resolved', 'dismissed')),
    actor_user_id       uuid NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    resolved_by_user_id uuid NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    created_at          timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_inc_created CHECK (isfinite(created_at)),
    resolved_at         timestamptz NULL CONSTRAINT ck_mag_inc_resolved CHECK (resolved_at IS NULL OR isfinite(resolved_at)),
    CONSTRAINT uq_mag_inc_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_inc_item FOREIGN KEY (workspace_id, item_id)
        REFERENCES magatzem.items(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_inc_loc FOREIGN KEY (workspace_id, location_id)
        REFERENCES magatzem.locations(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_inc_ro FOREIGN KEY (workspace_id, restock_order_id)
        REFERENCES magatzem.restock_orders(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_inc_batch FOREIGN KEY (workspace_id, batch_id)
        REFERENCES magatzem.batches(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_inc_sess FOREIGN KEY (workspace_id, scan_session_id)
        REFERENCES magatzem.external_scan_sessions(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_inc_photo FOREIGN KEY (workspace_id, photo_media_id)
        REFERENCES magatzem.media_assets(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_incidents_open
    ON magatzem.incidents (workspace_id, status, created_at DESC);
