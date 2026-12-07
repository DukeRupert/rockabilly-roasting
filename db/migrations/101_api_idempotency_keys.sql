-- +goose Up
--
-- The answers to API writes, by the token and Idempotency-Key that made them.
-- A write records its answer here in its own transaction, so a retry with the
-- same key gets the same answer and the write happens once; the same key with
-- a different request is refused. The primary key is what makes two
-- concurrent retries write once: the second one's insert fails and its whole
-- transaction with it.
--
-- request_hash is the SHA-256 hex of the route, path and body. response is
-- what the write answered, which an API answer never holds a secret in.
-- Ported from hiri-core's 030.

CREATE TABLE api_idempotency_keys (
    token_id uuid NOT NULL REFERENCES api_tokens(id),
    key text NOT NULL,
    route text NOT NULL,
    request_hash text NOT NULL,
    status integer NOT NULL,
    response jsonb NOT NULL,
    created_at timestamptz DEFAULT now() NOT NULL,
    PRIMARY KEY (token_id, key)
);

-- +goose Down
DROP TABLE api_idempotency_keys;
