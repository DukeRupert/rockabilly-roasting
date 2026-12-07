-- name: GetAPIIdempotencyKey :one
SELECT * FROM api_idempotency_keys WHERE token_id = $1 AND key = $2;

-- name: InsertAPIIdempotencyKey :exec
INSERT INTO api_idempotency_keys (token_id, key, route, request_hash, status, response)
VALUES ($1, $2, $3, $4, $5, $6);
