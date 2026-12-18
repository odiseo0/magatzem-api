-- Migration 0005: Authentik OIDC external identity columns on users and removal of local refresh_tokens.

-- 1. Allow nullable password_hash and pair external OIDC identity (auth_issuer, external_subject).
ALTER TABLE magatzem.users
    ALTER COLUMN password_hash DROP NOT NULL,
    DROP CONSTRAINT IF EXISTS ck_mag_users_pw_ne,
    ADD CONSTRAINT ck_mag_users_pw_ne CHECK (password_hash IS NULL OR btrim(password_hash) <> ''),
    ADD COLUMN IF NOT EXISTS auth_issuer text NULL,
    ADD COLUMN IF NOT EXISTS external_subject text NULL,
    ADD CONSTRAINT ck_mag_users_oidc_pair CHECK (
        (auth_issuer IS NULL AND external_subject IS NULL)
        OR (btrim(auth_issuer) <> '' AND btrim(external_subject) <> '')
    );

CREATE UNIQUE INDEX IF NOT EXISTS uq_mag_users_oidc_sub
    ON magatzem.users (auth_issuer, external_subject)
    WHERE auth_issuer IS NOT NULL AND external_subject IS NOT NULL;

-- 2. Drop local refresh_tokens table (Authentik owns user session/refresh lifecycle via OIDC).
DROP TABLE IF EXISTS magatzem.refresh_tokens;
