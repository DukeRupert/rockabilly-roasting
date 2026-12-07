-- name: CreateAPIToken :one
INSERT INTO api_tokens (id, staff_id, name, secret_hash, scopes, expires_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetAPIToken :one
SELECT * FROM api_tokens WHERE id = $1;

-- name: ListAPITokensForStaff :many
SELECT * FROM api_tokens WHERE staff_id = ANY(@staff_ids::uuid[]) ORDER BY created_at DESC, id;

-- name: RevokeAPIToken :exec
UPDATE api_tokens SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeAPITokensForStaff :many
UPDATE api_tokens SET revoked_at = now()
WHERE staff_id = $1 AND revoked_at IS NULL
RETURNING id;

-- name: TouchAPITokenLastUsed :exec
-- At most once a minute, so a busy token costs one write a minute.
UPDATE api_tokens SET last_used_at = now(), last_used_ip = $2
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute');
