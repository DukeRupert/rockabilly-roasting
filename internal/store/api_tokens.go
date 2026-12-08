package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store/sqlcgen"
)

// APITokenStore provides database access for staff personal access tokens.
// The secret's hash goes in and, for authentication only, comes back out;
// domain.APIToken never carries it.
type APITokenStore struct{}

// NewAPITokenStore creates a new APITokenStore.
func NewAPITokenStore() *APITokenStore {
	return &APITokenStore{}
}

// CreateAPITokenParams is a token to insert. SecretHash is the SHA-256 hex of
// the secret, never the secret.
type CreateAPITokenParams struct {
	ID         uuid.UUID
	StaffID    uuid.UUID
	Name       string
	SecretHash string
	Scopes     []string
	ExpiresAt  time.Time
}

// Create inserts a token.
func (s *APITokenStore) Create(ctx context.Context, tx pgx.Tx, p CreateAPITokenParams) (*domain.APIToken, error) {
	row, err := sqlcgen.New(tx).CreateAPIToken(ctx, sqlcgen.CreateAPITokenParams{
		ID:         p.ID,
		StaffID:    p.StaffID,
		Name:       p.Name,
		SecretHash: p.SecretHash,
		Scopes:     p.Scopes,
		ExpiresAt:  p.ExpiresAt,
	})
	if err != nil {
		return nil, fmt.Errorf("insert api token: %w", err)
	}
	return apiTokenFromRow(row), nil
}

// GetForAuthentication returns the token with id and the hash its secret must
// match. pgx.ErrNoRows when there is no such token.
func (s *APITokenStore) GetForAuthentication(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.APIToken, string, error) {
	row, err := sqlcgen.New(tx).GetAPIToken(ctx, id)
	if err != nil {
		return nil, "", fmt.Errorf("get api token: %w", err)
	}
	return apiTokenFromRow(row), row.SecretHash, nil
}

// Get returns the token with id. pgx.ErrNoRows when there is none.
func (s *APITokenStore) Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.APIToken, error) {
	row, err := sqlcgen.New(tx).GetAPIToken(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get api token: %w", err)
	}
	return apiTokenFromRow(row), nil
}

// ListForStaff returns the tokens the members in staffIDs own, newest first,
// revoked and expired ones included.
func (s *APITokenStore) ListForStaff(ctx context.Context, tx pgx.Tx, staffIDs []uuid.UUID) ([]domain.APIToken, error) {
	rows, err := sqlcgen.New(tx).ListAPITokensForStaff(ctx, staffIDs)
	if err != nil {
		return nil, fmt.Errorf("list api tokens: %w", err)
	}
	out := make([]domain.APIToken, 0, len(rows))
	for _, r := range rows {
		out = append(out, *apiTokenFromRow(r))
	}
	return out, nil
}

// Revoke marks a token revoked. A token already revoked keeps its time.
func (s *APITokenStore) Revoke(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := sqlcgen.New(tx).RevokeAPIToken(ctx, id); err != nil {
		return fmt.Errorf("revoke api token: %w", err)
	}
	return nil
}

// RevokeAllForStaff marks every unrevoked token staffID owns revoked, and
// returns their ids.
func (s *APITokenStore) RevokeAllForStaff(ctx context.Context, tx pgx.Tx, staffID uuid.UUID) ([]uuid.UUID, error) {
	ids, err := sqlcgen.New(tx).RevokeAPITokensForStaff(ctx, staffID)
	if err != nil {
		return nil, fmt.Errorf("revoke api tokens for staff: %w", err)
	}
	return ids, nil
}

// TouchLastUsed records a use from ip, at most once a minute.
func (s *APITokenStore) TouchLastUsed(ctx context.Context, tx pgx.Tx, id uuid.UUID, ip string) error {
	var addr *string
	if ip != "" {
		addr = &ip
	}
	if err := sqlcgen.New(tx).TouchAPITokenLastUsed(ctx, sqlcgen.TouchAPITokenLastUsedParams{ID: id, LastUsedIp: addr}); err != nil {
		return fmt.Errorf("touch api token: %w", err)
	}
	return nil
}

func apiTokenFromRow(r sqlcgen.ApiToken) *domain.APIToken {
	return &domain.APIToken{
		ID:         r.ID,
		StaffID:    r.StaffID,
		Name:       r.Name,
		Scopes:     r.Scopes,
		CreatedAt:  r.CreatedAt,
		ExpiresAt:  r.ExpiresAt,
		LastUsedAt: timestampFromPG(r.LastUsedAt),
		LastUsedIP: r.LastUsedIp,
		RevokedAt:  timestampFromPG(r.RevokedAt),
	}
}
