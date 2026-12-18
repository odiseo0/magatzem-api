-- Migration 0001: Schema bootstrap, UUIDv7 validator, runtime role, identity, RBAC, and media assets.
-- Source: https://www.rfc-editor.org/rfc/rfc9562.html#section-5.7

CREATE SCHEMA IF NOT EXISTS magatzem;

-- Validate RFC 9562 UUID version 7 (nibble 15 = '7') and variant (nibble 20 in 8,9,a,b).
CREATE OR REPLACE FUNCTION magatzem.is_uuidv7(u uuid)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
STRICT
PARALLEL SAFE
AS $$
    SELECT substr(u::text, 15, 1) = '7'
       AND substr(u::text, 20, 1) IN ('8', '9', 'a', 'b');
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'magatzem_runtime') THEN
        CREATE ROLE magatzem_runtime NOLOGIN;
    END IF;
EXCEPTION
    WHEN insufficient_privilege THEN
        RAISE NOTICE 'skipping creation of role magatzem_runtime due to insufficient privileges';
END
$$;

CREATE TABLE IF NOT EXISTS magatzem.users (
    id            uuid PRIMARY KEY CONSTRAINT ck_mag_users_id_v7 CHECK (magatzem.is_uuidv7(id)),
    email         text NOT NULL CONSTRAINT ck_mag_users_email_ne CHECK (btrim(email) <> ''),
    password_hash text NOT NULL CONSTRAINT ck_mag_users_pw_ne CHECK (btrim(password_hash) <> ''),
    full_name     text NOT NULL CONSTRAINT ck_mag_users_name_ne CHECK (btrim(full_name) <> ''),
    status        text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_users_status CHECK (status IN ('active', 'disabled')),
    created_at    timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_users_created CHECK (isfinite(created_at)),
    updated_at    timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_users_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version       integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_users_ver CHECK (version >= 1)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_users_email
    ON magatzem.users (lower(btrim(email)));

CREATE TABLE IF NOT EXISTS magatzem.refresh_tokens (
    id              uuid PRIMARY KEY CONSTRAINT ck_mag_rt_id_v7 CHECK (magatzem.is_uuidv7(id)),
    user_id         uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    token_hash      text NOT NULL CONSTRAINT ck_mag_rt_hash CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    rotated_from_id uuid NULL REFERENCES magatzem.refresh_tokens(id) ON DELETE RESTRICT CONSTRAINT ck_mag_rt_rot_ne CHECK (rotated_from_id IS NULL OR rotated_from_id <> id),
    expires_at      timestamptz NOT NULL CONSTRAINT ck_mag_rt_exp CHECK (isfinite(expires_at)),
    revoked_at      timestamptz NULL CONSTRAINT ck_mag_rt_rev CHECK (revoked_at IS NULL OR isfinite(revoked_at)),
    created_at      timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_rt_created CHECK (isfinite(created_at)),
    CONSTRAINT ck_mag_rt_exp_gt_created CHECK (expires_at > created_at)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_refresh_token_hash
    ON magatzem.refresh_tokens (token_hash);

CREATE INDEX IF NOT EXISTS ix_mag_refresh_user
    ON magatzem.refresh_tokens (user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS magatzem.workspaces (
    id               uuid PRIMARY KEY CONSTRAINT ck_mag_ws_id_v7 CHECK (magatzem.is_uuidv7(id)),
    name             text NOT NULL CONSTRAINT ck_mag_ws_name_ne CHECK (btrim(name) <> ''),
    time_zone        text NOT NULL DEFAULT 'UTC' CONSTRAINT ck_mag_ws_tz_ne CHECK (btrim(time_zone) <> ''),
    default_currency text NOT NULL DEFAULT 'USD' CONSTRAINT ck_mag_ws_curr CHECK (default_currency ~ '^[A-Z]{3}$'),
    status           text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_ws_status CHECK (status IN ('active', 'archived')),
    created_at       timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ws_created CHECK (isfinite(created_at)),
    updated_at       timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_ws_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version          integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_ws_ver CHECK (version >= 1)
);

CREATE TABLE IF NOT EXISTS magatzem.workspace_members (
    id               uuid PRIMARY KEY CONSTRAINT ck_mag_mem_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id     uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    user_id          uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    role             text NOT NULL CONSTRAINT ck_mag_mem_role CHECK (role IN ('owner', 'member')),
    inventory_read   text NOT NULL DEFAULT 'none' CONSTRAINT ck_mag_mem_read CHECK (inventory_read IN ('none', 'granted')),
    inventory_use    text NOT NULL DEFAULT 'none' CONSTRAINT ck_mag_mem_use CHECK (inventory_use IN ('none', 'granted')),
    inventory_manage text NOT NULL DEFAULT 'none' CONSTRAINT ck_mag_mem_manage CHECK (inventory_manage IN ('none', 'granted')),
    analytics_read   text NOT NULL DEFAULT 'none' CONSTRAINT ck_mag_mem_analytics CHECK (analytics_read IN ('none', 'granted')),
    status           text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_mem_status CHECK (status IN ('active', 'revoked')),
    created_at       timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_mem_created CHECK (isfinite(created_at)),
    updated_at       timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_mem_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    version          integer NOT NULL DEFAULT 1 CONSTRAINT ck_mag_mem_ver CHECK (version >= 1),
    CONSTRAINT ck_mag_members_owner_all CHECK (
        role <> 'owner'
        OR (
            inventory_read = 'granted'
            AND inventory_use = 'granted'
            AND inventory_manage = 'granted'
            AND analytics_read = 'granted'
        )
    ),
    CONSTRAINT uq_mag_members_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_members_ws_user UNIQUE (workspace_id, user_id)
);

CREATE TABLE IF NOT EXISTS magatzem.integration_tokens (
    id                 uuid PRIMARY KEY CONSTRAINT ck_mag_itok_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id       uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    name               text NOT NULL CONSTRAINT ck_mag_itok_name_ne CHECK (btrim(name) <> ''),
    token_prefix       text NOT NULL CONSTRAINT ck_mag_itok_pfx_ne CHECK (btrim(token_prefix) <> ''),
    token_hash         text NOT NULL CONSTRAINT ck_mag_itok_hash CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    scopes             text[] NOT NULL CONSTRAINT ck_mag_itok_scopes CHECK (
        cardinality(scopes) >= 1
        AND scopes <@ ARRAY['rfid:ingest', 'inventory:read', 'inventory:use', 'inventory:manage']::text[]
    ),
    status             text NOT NULL DEFAULT 'active' CONSTRAINT ck_mag_itok_status CHECK (status IN ('active', 'revoked')),
    expires_at         timestamptz NULL CONSTRAINT ck_mag_itok_exp CHECK (expires_at IS NULL OR isfinite(expires_at)),
    last_used_at       timestamptz NULL CONSTRAINT ck_mag_itok_used CHECK (last_used_at IS NULL OR isfinite(last_used_at)),
    created_by_user_id uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    created_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_itok_created CHECK (isfinite(created_at)),
    updated_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_itok_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    CONSTRAINT uq_mag_int_tokens_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_int_tokens_hash UNIQUE (token_hash)
);

CREATE TABLE IF NOT EXISTS magatzem.media_assets (
    id                 uuid PRIMARY KEY CONSTRAINT ck_mag_media_id_v7 CHECK (magatzem.is_uuidv7(id)),
    workspace_id       uuid NOT NULL REFERENCES magatzem.workspaces(id) ON DELETE RESTRICT,
    bucket             text NOT NULL CONSTRAINT ck_mag_media_bkt_ne CHECK (btrim(bucket) <> ''),
    object_key         text NOT NULL CONSTRAINT ck_mag_media_key_ne CHECK (btrim(object_key) <> ''),
    purpose            text NOT NULL CONSTRAINT ck_mag_media_purpose CHECK (purpose IN ('item_photo', 'incident_photo', 'document')),
    mime_type          text NOT NULL CONSTRAINT ck_mag_media_mime_ne CHECK (btrim(mime_type) <> ''),
    byte_size          bigint NOT NULL CONSTRAINT ck_mag_media_size CHECK (byte_size > 0),
    sha256             text NULL CONSTRAINT ck_mag_media_sha256 CHECK (sha256 IS NULL OR sha256 ~ '^[0-9a-f]{64}$'),
    status             text NOT NULL DEFAULT 'pending_upload' CONSTRAINT ck_mag_media_status CHECK (status IN ('pending_upload', 'ready', 'deleted')),
    created_by_user_id uuid NOT NULL REFERENCES magatzem.users(id) ON DELETE RESTRICT,
    confirmed_at       timestamptz NULL CONSTRAINT ck_mag_media_conf CHECK (confirmed_at IS NULL OR isfinite(confirmed_at)),
    created_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_media_created CHECK (isfinite(created_at)),
    updated_at         timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CONSTRAINT ck_mag_media_updated CHECK (isfinite(updated_at) AND updated_at >= created_at),
    CONSTRAINT uq_mag_media_ws_id UNIQUE (workspace_id, id),
    CONSTRAINT uq_mag_media_bucket_key UNIQUE (bucket, object_key)
);

CREATE INDEX IF NOT EXISTS ix_mag_media_status
    ON magatzem.media_assets (workspace_id, status, created_at DESC);
