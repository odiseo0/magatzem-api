-- Migration 0006: Guard ck_mag_users_oidc_pair against SQL three-valued NULL evaluation.

ALTER TABLE magatzem.users
    DROP CONSTRAINT IF EXISTS ck_mag_users_oidc_pair,
    ADD CONSTRAINT ck_mag_users_oidc_pair CHECK (
        (auth_issuer IS NULL AND external_subject IS NULL)
        OR (
            auth_issuer IS NOT NULL
            AND external_subject IS NOT NULL
            AND btrim(auth_issuer) <> ''
            AND btrim(external_subject) <> ''
        )
    );
