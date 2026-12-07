package app

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/store"
)

// APIIdempotencyService keeps the answers to API writes by token and
// Idempotency-Key. A write records its answer
// in its own transaction; a retry with the same key and the same request gets
// that answer back, and the same key with a different request is refused.
type APIIdempotencyService struct {
	keys *store.APIIdempotencyStore
}

// NewAPIIdempotencyService creates a new APIIdempotencyService.
func NewAPIIdempotencyService(keys *store.APIIdempotencyStore) *APIIdempotencyService {
	return &APIIdempotencyService{keys: keys}
}

// IdempotentAnswer is a write's recorded answer.
type IdempotentAnswer struct {
	Status int
	Body   []byte
}

// Replay returns the answer recorded for tokenID's key, or nil when the key is
// new. A key recorded for a different request (route, path or body) is
// ErrIdempotencyKeyReused.
func (s *APIIdempotencyService) Replay(ctx context.Context, tx pgx.Tx, tokenID uuid.UUID, key, route, requestHash string) (*IdempotentAnswer, error) {
	rec, err := s.keys.Get(ctx, tx, tokenID, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if rec.Route != route || rec.RequestHash != requestHash {
		return nil, ErrIdempotencyKeyReused
	}
	return &IdempotentAnswer{Status: rec.Status, Body: rec.Response}, nil
}

// Claim is Replay under a lock on tokenID's key, held until tx ends: the
// write's transaction takes it before it runs, so a second request with the
// key waits for the first to commit and is then answered from what it kept,
// rather than running the write against an order the first already moved
// (and failing as, say, already fulfilled).
func (s *APIIdempotencyService) Claim(ctx context.Context, tx pgx.Tx, tokenID uuid.UUID, key, route, requestHash string) (*IdempotentAnswer, error) {
	if err := s.keys.Lock(ctx, tx, tokenID, key); err != nil {
		return nil, err
	}
	return s.Replay(ctx, tx, tokenID, key, route, requestHash)
}

// Record keeps a write's answer under tokenID's key, in the write's own
// transaction. A key another request recorded first, while this one ran, is
// ErrIdempotencyKeyRace, and the caller's transaction is done: roll it back,
// and replay the answer that was kept.
func (s *APIIdempotencyService) Record(ctx context.Context, tx pgx.Tx, tokenID uuid.UUID, key, route, requestHash string, status int, body []byte) error {
	err := s.keys.Insert(ctx, tx, store.APIIdempotencyRecord{
		TokenID: tokenID, Key: key, Route: route, RequestHash: requestHash, Status: status, Response: body,
	})
	if errors.Is(err, store.ErrDuplicate) {
		return ErrIdempotencyKeyRace
	}
	return err
}
