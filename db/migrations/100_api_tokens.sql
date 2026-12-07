-- +goose Up
--
-- Personal access tokens: a staff member's credential for the JSON API at
-- /api/v1. A token is presented as hiri_pat_<id>_<secret>; the row is found
-- by id and the secret checked against its SHA-256 hex, so the secret itself
-- is never stored.
--
-- A token belongs to one member and acts as them, narrowed to its scopes
-- (permission strings from platform/auth). It always expires, and revoking
-- it sets revoked_at rather than deleting the row, so the list keeps what a
-- token was and when it last ran. Deactivating the member revokes every
-- token they own (StaffService.SetActive). Ported from hiri-core's 029.

CREATE TABLE api_tokens (
    id uuid PRIMARY KEY,
    staff_id uuid NOT NULL REFERENCES staff(id),
    name text NOT NULL,
    secret_hash text NOT NULL,
    scopes text[] NOT NULL,
    created_at timestamptz DEFAULT now() NOT NULL,
    expires_at timestamptz NOT NULL,
    last_used_at timestamptz,
    last_used_ip text,
    revoked_at timestamptz,
    CONSTRAINT api_tokens_have_scopes CHECK (cardinality(scopes) > 0),
    CONSTRAINT api_tokens_expire_after_creation CHECK (expires_at > created_at)
);

CREATE INDEX api_tokens_staff_id_idx ON api_tokens (staff_id);

-- +goose Down
DROP TABLE api_tokens;
