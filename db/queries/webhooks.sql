-- name: CreateWebhookEvent :one
INSERT INTO webhook_events (id, provider, event_id, event_type, payload)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (provider, event_id) DO NOTHING
RETURNING *;

-- name: GetWebhookEventByProviderAndEventID :one
SELECT * FROM webhook_events
WHERE provider = $1 AND event_id = $2;

-- name: GetWebhookEventByIDForUpdate :one
-- The worker takes the row lock so two workers (or a worker and a manual
-- replay) can never process one event at the same time; the second waits,
-- then sees processed_at set and does nothing.
SELECT * FROM webhook_events
WHERE id = $1
FOR UPDATE;

-- name: MarkWebhookEventProcessed :exec
-- A retry that finally succeeds clears the failure left by earlier attempts,
-- so "failed_at set and processed_at null" always means "still stuck".
UPDATE webhook_events
SET processed_at = now(), failed_at = NULL, failure_reason = NULL
WHERE id = $1;

-- name: MarkWebhookEventFailed :exec
UPDATE webhook_events
SET failed_at = now(), failure_reason = $2
WHERE id = $1;

-- name: ListUnprocessedWebhookEvents :many
SELECT * FROM webhook_events
WHERE processed_at IS NULL AND failed_at IS NULL
ORDER BY created_at ASC;
