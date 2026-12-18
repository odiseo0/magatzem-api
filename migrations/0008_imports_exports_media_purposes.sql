-- Migration 0008: Bulk imports, async/sync exports, mapping templates, and media purposes hardening.
-- Source: https://www.postgresql.org/docs/16/sql-createtable.html
-- Source: https://www.postgresql.org/docs/16/sql-altertable.html

-- 1. Expand media_assets.purpose to support import_file and export_report.
ALTER TABLE magatzem.media_assets
    DROP CONSTRAINT IF EXISTS ck_mag_media_purpose;

ALTER TABLE magatzem.media_assets
    ADD CONSTRAINT ck_mag_media_purpose CHECK (
        purpose IN ('item_photo', 'incident_photo', 'document', 'import_file', 'export_report')
    );

-- 2. Staging jobs for bulk Excel/CSV imports.
CREATE TABLE IF NOT EXISTS magatzem.import_jobs (
    id                    uuid PRIMARY KEY CONSTRAINT ck_mag_ij_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id          uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    entity_kind           text NOT NULL CONSTRAINT ck_mag_ij_entity CHECK (
        entity_kind IN ('locations', 'suppliers', 'items', 'item_uoms', 'rfid_tags', 'initial_stock')
    ),
    source_media_id       uuid NOT NULL,
    error_report_media_id uuid NULL,
    file_format           text NOT NULL CONSTRAINT ck_mag_ij_fmt CHECK (file_format IN ('xlsx', 'csv')),
    sheet_name            text NULL CONSTRAINT ck_mag_ij_sheet CHECK (sheet_name IS NULL OR btrim(sheet_name) <> ''),
    header_row            integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_ij_hdr_row CHECK (header_row >= 1 AND header_row <= 20),
    encoding_used         text NOT NULL DEFAULT 'utf-8' CONSTRAINT ck_mag_ij_enc CHECK (
        encoding_used IN ('utf-8', 'windows-1252', 'utf-16le', 'utf-16be')
    ),
    delimiter_used        text NULL CONSTRAINT ck_mag_ij_delim CHECK (
        delimiter_used IS NULL OR delimiter_used IN (',', ';', E'\t')
    ),
    import_mode           text NOT NULL DEFAULT 'create_only' CONSTRAINT ck_mag_ij_mode CHECK (
        import_mode IN ('create_only', 'upsert')
    ),
    commit_policy         text NOT NULL DEFAULT 'all_or_nothing' CONSTRAINT ck_mag_ij_policy CHECK (
        commit_policy IN ('all_or_nothing', 'valid_only')
    ),
    date_format           text NOT NULL DEFAULT 'iso' CONSTRAINT ck_mag_ij_datefmt CHECK (
        date_format IN ('iso', 'dmy', 'mdy')
    ),
    decimal_format        text NOT NULL DEFAULT 'dot_decimal' CONSTRAINT ck_mag_ij_decfmt CHECK (
        decimal_format IN ('dot_decimal', 'comma_decimal')
    ),
    mapping_json          jsonb NOT NULL DEFAULT '{}'::jsonb CONSTRAINT ck_mag_ij_map_obj CHECK (
        jsonb_typeof(mapping_json) = 'object'
    ),
    preview_json          jsonb NOT NULL DEFAULT '{}'::jsonb CONSTRAINT ck_mag_ij_prev_obj CHECK (
        jsonb_typeof(preview_json) = 'object'
    ),
    warnings_json         jsonb NOT NULL DEFAULT '[]'::jsonb CONSTRAINT ck_mag_ij_warn_arr CHECK (
        jsonb_typeof(warnings_json) = 'array'
    ),
    status                text NOT NULL DEFAULT 'previewed' CONSTRAINT ck_mag_ij_status CHECK (
        status IN ('uploaded', 'previewed', 'validated', 'committing', 'completed', 'completed_with_errors', 'failed')
    ),
    total_rows            integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_ij_tot CHECK (total_rows >= 0),
    valid_rows            integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_ij_val CHECK (valid_rows >= 0),
    error_rows            integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_ij_err CHECK (error_rows >= 0),
    committed_rows        integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_ij_com CHECK (committed_rows >= 0),
    skipped_rows          integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_ij_skip CHECK (skipped_rows >= 0),
    error_summary         text NULL,
    created_by_user_id    uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    started_at            timestamptz NULL CONSTRAINT ck_mag_ij_start CHECK (started_at IS NULL OR isfinite(started_at)),
    finished_at           timestamptz NULL CONSTRAINT ck_mag_ij_fin CHECK (finished_at IS NULL OR isfinite(finished_at)),
    created_at            timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ij_crt CHECK (isfinite(created_at)),
    updated_at            timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ij_upd CHECK (
        isfinite(updated_at) AND updated_at >= created_at
    ),
    CONSTRAINT uq_mag_ij_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT ck_mag_ij_init_rules CHECK (
        entity_kind <> 'initial_stock' OR (import_mode = 'create_only' AND commit_policy = 'all_or_nothing')
    ),
    CONSTRAINT fk_mag_ij_src_media FOREIGN KEY (workspace_id, source_media_id)
        REFERENCES magatzem.media_assets(workspace_id, id) ON DELETE RESTRICT,
    CONSTRAINT fk_mag_ij_err_media FOREIGN KEY (workspace_id, error_report_media_id)
        REFERENCES magatzem.media_assets(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_ij_ws_created
    ON magatzem.import_jobs (workspace_id, created_at DESC, id);

CREATE INDEX IF NOT EXISTS ix_mag_ij_committing
    ON magatzem.import_jobs (created_at ASC, id)
    WHERE status = 'committing';

-- 3. Normalized staging rows with real UUIDv7 operation_id and per-row idempotency state.
CREATE TABLE IF NOT EXISTS magatzem.import_job_rows (
    id                  uuid PRIMARY KEY CONSTRAINT ck_mag_ijr_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id        uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    import_job_id       uuid NOT NULL,
    row_number          integer NOT NULL CONSTRAINT ck_mag_ijr_rownum CHECK (row_number >= 1),
    row_operation_id    uuid NOT NULL CONSTRAINT ck_mag_ijr_op_v7 CHECK (magatzem.is_uuidv7(row_operation_id)),
    row_status          text NOT NULL DEFAULT 'pending' CONSTRAINT ck_mag_ijr_status CHECK (
        row_status IN ('pending', 'valid', 'error', 'committed', 'skipped')
    ),
    natural_key         text NULL,
    raw_json            jsonb NOT NULL DEFAULT '{}'::jsonb,
    normalized_json     jsonb NULL,
    errors_json         jsonb NOT NULL DEFAULT '[]'::jsonb CONSTRAINT ck_mag_ijr_err_arr CHECK (
        jsonb_typeof(errors_json) = 'array'
    ),
    committed_entity_id uuid NULL CONSTRAINT ck_mag_ijr_ent_v7 CHECK (
        committed_entity_id IS NULL OR magatzem.is_uuidv7(committed_entity_id)
    ),
    created_at          timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ijr_crt CHECK (isfinite(created_at)),
    updated_at          timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ijr_upd CHECK (
        isfinite(updated_at) AND updated_at >= created_at
    ),
    CONSTRAINT uq_mag_ijr_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_ijr_job_row UNIQUE (workspace_id, import_job_id, row_number),
    CONSTRAINT uq_mag_ijr_job_op UNIQUE (workspace_id, import_job_id, row_operation_id),
    CONSTRAINT fk_mag_ijr_job FOREIGN KEY (workspace_id, import_job_id)
        REFERENCES magatzem.import_jobs(workspace_id, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS ix_mag_ijr_job_status
    ON magatzem.import_job_rows (workspace_id, import_job_id, row_status, row_number);

-- 4. Reusable column mapping templates per workspace and entity.
CREATE TABLE IF NOT EXISTS magatzem.import_mapping_templates (
    id                 uuid PRIMARY KEY CONSTRAINT ck_mag_imt_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id       uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    entity_kind        text NOT NULL CONSTRAINT ck_mag_imt_entity CHECK (
        entity_kind IN ('locations', 'suppliers', 'items', 'item_uoms', 'rfid_tags', 'initial_stock')
    ),
    name               text NOT NULL CONSTRAINT ck_mag_imt_name_ne CHECK (btrim(name) <> ''),
    mapping_json       jsonb NOT NULL CONSTRAINT ck_mag_imt_map_obj CHECK (jsonb_typeof(mapping_json) = 'object'),
    options_json       jsonb NOT NULL DEFAULT '{}'::jsonb CONSTRAINT ck_mag_imt_opt_obj CHECK (
        jsonb_typeof(options_json) = 'object'
    ),
    created_by_user_id uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    created_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_imt_crt CHECK (isfinite(created_at)),
    updated_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_imt_upd CHECK (
        isfinite(updated_at) AND updated_at >= created_at
    ),
    CONSTRAINT uq_mag_imt_ws_id UNIQUE (workspace_id, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_imt_ws_ent_name
    ON magatzem.import_mapping_templates (workspace_id, entity_kind, lower(btrim(name)));

-- 5. Async export jobs backed by Garage S3.
CREATE TABLE IF NOT EXISTS magatzem.export_jobs (
    id                 uuid PRIMARY KEY CONSTRAINT ck_mag_ej_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id       uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    report_kind        text NOT NULL CONSTRAINT ck_mag_ej_kind CHECK (
        report_kind IN ('inventory_stock', 'kardex_movements', 'catalog_visual', 'abc_classification', 'replenishment', 'weekly_kpis')
    ),
    format             text NOT NULL CONSTRAINT ck_mag_ej_fmt CHECK (format IN ('xlsx', 'csv', 'pdf')),
    params_json        jsonb NOT NULL DEFAULT '{}'::jsonb CONSTRAINT ck_mag_ej_prm_obj CHECK (
        jsonb_typeof(params_json) = 'object'
    ),
    status             text NOT NULL DEFAULT 'queued' CONSTRAINT ck_mag_ej_status CHECK (
        status IN ('queued', 'running', 'completed', 'failed')
    ),
    result_media_id    uuid NULL,
    row_count          integer NOT NULL DEFAULT 0 CONSTRAINT ck_mag_ej_rows CHECK (row_count >= 0),
    error_message      text NULL,
    created_by_user_id uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    started_at         timestamptz NULL CONSTRAINT ck_mag_ej_start CHECK (started_at IS NULL OR isfinite(started_at)),
    finished_at        timestamptz NULL CONSTRAINT ck_mag_ej_fin CHECK (finished_at IS NULL OR isfinite(finished_at)),
    expires_at         timestamptz NULL CONSTRAINT ck_mag_ej_exp CHECK (expires_at IS NULL OR isfinite(expires_at)),
    created_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ej_crt CHECK (isfinite(created_at)),
    updated_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ej_upd CHECK (
        isfinite(updated_at) AND updated_at >= created_at
    ),
    CONSTRAINT uq_mag_ej_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT fk_mag_ej_res_media FOREIGN KEY (workspace_id, result_media_id)
        REFERENCES magatzem.media_assets(workspace_id, id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS ix_mag_ej_ws_created
    ON magatzem.export_jobs (workspace_id, created_at DESC, id);

CREATE INDEX IF NOT EXISTS ix_mag_ej_queue
    ON magatzem.export_jobs (created_at ASC, id)
    WHERE status IN ('queued', 'running');

-- 6. Grant runtime permissions on the 4 new Phase 3 tables.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'magatzem_runtime') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON
            magatzem.import_jobs,
            magatzem.import_job_rows,
            magatzem.import_mapping_templates,
            magatzem.export_jobs
        TO magatzem_runtime;
    END IF;
EXCEPTION
    WHEN insufficient_privilege THEN
        RAISE NOTICE 'skipping grants on magatzem_runtime due to insufficient privileges';
END
$$;
