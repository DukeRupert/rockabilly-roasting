package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dukerupert/hiri/internal/store/sqlcgen"
)

// ErrDuplicate is an insert that met a row already holding its key. It is
// how a store method says so without the driver's error leaving the store.
var ErrDuplicate = errors.New("duplicate key")

// APIIdempotencyStore keeps the answers to API writes by token and key.
type APIIdempotencyStore struct{}

// NewAPIIdempotencyStore creates a new APIIdempotencyStore.
func NewAPIIdempotencyStore() *APIIdempotencyStore { return &APIIdempotencyStore{} }

// APIIdempotencyRecord is a write's recorded answer.
type APIIdempotencyRecord struct {
	TokenID     uuid.UUID
	Key         string
	Route       string
	RequestHash string
	Status      int
	Response    []byte
	CreatedAt   time.Time
}

// Get returns the answer recorded for tokenID's key. pgx.ErrNoRows when none.
func (s *APIIdempotencyStore) Get(ctx context.Context, tx pgx.Tx, tokenID uuid.UUID, key string) (*APIIdempotencyRecord, error) {
	row, err := sqlcgen.New(tx).GetAPIIdempotencyKey(ctx, sqlcgen.GetAPIIdempotencyKeyParams{TokenID: tokenID, Key: key})
	if err != nil {
		return nil, fmt.Errorf("get api idempotency key: %w", err)
	}
	return &APIIdempotencyRecord{
		TokenID: row.TokenID, Key: row.Key, Route: row.Route, RequestHash: row.RequestHash,
		Status: int(row.Status), Response: row.Response, CreatedAt: row.CreatedAt,
	}, nil
}

// Insert records a write's answer. ErrDuplicate when the key already has
// one, which fails the transaction it was asked in.
func (s *APIIdempotencyStore) Insert(ctx context.Context, tx pgx.Tx, r APIIdempotencyRecord) error {
	err := sqlcgen.New(tx).InsertAPIIdempotencyKey(ctx, sqlcgen.InsertAPIIdempotencyKeyParams{
		TokenID: r.TokenID, Key: r.Key, Route: r.Route, RequestHash: r.RequestHash,
		Status: int32(r.Status), Response: r.Response, //nolint:gosec // an HTTP status
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("insert api idempotency key: %w", ErrDuplicate)
	}
	if err != nil {
		return fmt.Errorf("insert api idempotency key: %w", err)
	}
	return nil
}

// Lock holds a transaction-scoped advisory lock on tokenID's key until tx
// ends, so two requests with one key run one after the other. Two different
// keys that hash alike only wait for each other.
func (s *APIIdempotencyStore) Lock(ctx context.Context, tx pgx.Tx, tokenID uuid.UUID, key string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "api_idempotency:"+tokenID.String()+":"+key); err != nil {
		return fmt.Errorf("lock idempotency key: %w", err)
	}
	return nil
}
