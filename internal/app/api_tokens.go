package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/store"
)

// Every token expires. A page that makes one offers the default; the service
// refuses anything past the maximum.
const (
	DefaultAPITokenLifetime = 90 * 24 * time.Hour
	MaxAPITokenLifetime     = 365 * 24 * time.Hour
	maxAPITokenNameLen      = 100
)

// APITokenService makes, checks and revokes staff personal access tokens. A
// token acts as its owner, narrowed to its scopes; who may make one
// (system:write) is the route's check, not this service's. Ported from
// hiri-core, with one addition: a member may also manage the tokens of an
// agent account, which cannot sign in to make its own (see mayManage).
type APITokenService struct {
	tokens *store.APITokenStore
	staff  *store.StaffStore
	audit  *audit.AuditWriter
	now    func() time.Time
}

// NewAPITokenService creates a new APITokenService.
func NewAPITokenService(tokens *store.APITokenStore, staff *store.StaffStore, audit *audit.AuditWriter) *APITokenService {
	return &APITokenService{tokens: tokens, staff: staff, audit: audit, now: time.Now}
}

// mayManage reports whether actor may make or revoke owner's tokens: their
// own, or an agent account's. An agent cannot sign in, so the admin who runs
// the token page makes its tokens; nobody makes a token for another person.
func mayManage(owner *domain.Staff, actor Actor) bool {
	if actor.ID == nil {
		return false
	}
	return *actor.ID == owner.ID || owner.Role.IsAgent()
}

// Create makes a token for owner and returns it with the token string, which
// is shown once and never again: only the secret's hash is stored. A member
// makes tokens for themselves or for an agent account (mayManage), every
// scope must be one of the owner's role's permissions, and expiresAt must be
// in the future and within MaxAPITokenLifetime.
func (s *APITokenService) Create(ctx context.Context, tx pgx.Tx, owner *domain.Staff, name string, scopes []string, expiresAt time.Time, actor Actor) (*domain.APIToken, string, error) {
	if !mayManage(owner, actor) {
		return nil, "", ErrAPITokenNotOwner
	}
	if !owner.IsActive {
		return nil, "", ErrStaffInactive
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", ErrAPITokenNameRequired
	}
	if utf8.RuneCountInString(name) > maxAPITokenNameLen {
		return nil, "", ErrAPITokenNameTooLong
	}
	scopes = slices.Compact(slices.Sorted(slices.Values(scopes)))
	if len(scopes) == 0 {
		return nil, "", ErrAPITokenScopesRequired
	}
	for _, scope := range scopes {
		if !auth.HasPermission(owner.Role, scope) {
			return nil, "", fmt.Errorf("%w: %s", ErrAPITokenScopeNotHeld, scope)
		}
	}
	now := s.now()
	if !expiresAt.After(now) || expiresAt.After(now.Add(MaxAPITokenLifetime)) {
		return nil, "", ErrAPITokenExpiry
	}

	secret, err := auth.NewAPITokenSecret()
	if err != nil {
		return nil, "", err
	}
	tok, err := s.tokens.Create(ctx, tx, store.CreateAPITokenParams{
		ID:         uuid.New(),
		StaffID:    owner.ID,
		Name:       name,
		SecretHash: auth.HashAPITokenSecret(secret),
		Scopes:     scopes,
		ExpiresAt:  expiresAt,
	})
	if err != nil {
		return nil, "", err
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditAPITokenCreated,
		ResourceType: "api_token",
		ResourceID:   tok.ID,
		After:        apiTokenSnapshot(tok),
	}); err != nil {
		return nil, "", fmt.Errorf("audit api token created: %w", err)
	}
	return tok, auth.FormatAPIToken(tok.ID, secret), nil
}

// apiTokenSnapshot is what the audit log keeps of a token: what it was for
// and what it could do, never its secret or the secret's hash.
func apiTokenSnapshot(t *domain.APIToken) map[string]any {
	return map[string]any{
		"staff_id":   t.StaffID,
		"name":       t.Name,
		"scopes":     t.Scopes,
		"expires_at": t.ExpiresAt,
	}
}

// Authenticate checks a presented token string and returns the token and its
// owner, and records the use from ip (at most once a minute). Every failure
// is ErrAPITokenInvalid, wrapped with the reason for the request's log line:
// the response must not say which part was wrong.
//
// The owner is read fresh, so a demotion narrows the token at once; the
// caller decides what the request may do from the owner's role and the
// token's scopes together.
func (s *APITokenService) Authenticate(ctx context.Context, tx pgx.Tx, rawToken, ip string) (*domain.APIToken, *domain.Staff, error) {
	invalid := func(reason string) (*domain.APIToken, *domain.Staff, error) {
		return nil, nil, fmt.Errorf("%w: %s", ErrAPITokenInvalid, reason)
	}
	id, secret, err := auth.ParseAPIToken(rawToken)
	if err != nil {
		return invalid("malformed")
	}
	tok, hash, err := s.tokens.GetForAuthentication(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return invalid("unknown token")
	}
	if err != nil {
		return nil, nil, err
	}
	if subtle.ConstantTimeCompare([]byte(auth.HashAPITokenSecret(secret)), []byte(hash)) != 1 {
		return invalid("wrong secret")
	}
	if tok.RevokedAt != nil {
		return invalid("revoked")
	}
	if !tok.Usable(s.now()) {
		return invalid("expired")
	}
	owner, err := s.staff.GetByID(ctx, tx, tok.StaffID)
	if errors.Is(err, pgx.ErrNoRows) {
		return invalid("owner not found")
	}
	if err != nil {
		return nil, nil, err
	}
	if !owner.IsActive {
		return invalid("owner inactive")
	}
	if err := s.tokens.TouchLastUsed(ctx, tx, tok.ID, ip); err != nil {
		return nil, nil, err
	}
	return tok, owner, nil
}

// ListForStaff returns the tokens the members in staffIDs own, newest first,
// revoked and expired ones included.
func (s *APITokenService) ListForStaff(ctx context.Context, tx pgx.Tx, staffIDs []uuid.UUID) ([]domain.APIToken, error) {
	return s.tokens.ListForStaff(ctx, tx, staffIDs)
}

// Revoke revokes token id, if actor may manage its owner's tokens (their own,
// or an agent's). Any other token is ErrAPITokenNotFound, as if it did not
// exist; one already revoked is left as it is.
func (s *APITokenService) Revoke(ctx context.Context, tx pgx.Tx, id uuid.UUID, actor Actor) error {
	tok, err := s.tokens.Get(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAPITokenNotFound
	}
	if err != nil {
		return err
	}
	owner, err := s.staff.GetByID(ctx, tx, tok.StaffID)
	if err != nil {
		return fmt.Errorf("get api token owner: %w", err)
	}
	if !mayManage(owner, actor) {
		return ErrAPITokenNotFound
	}
	if tok.RevokedAt != nil {
		return nil
	}
	if err := s.tokens.Revoke(ctx, tx, id); err != nil {
		return err
	}
	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditAPITokenRevoked,
		ResourceType: "api_token",
		ResourceID:   id,
		Metadata:     map[string]any{"staff_id": tok.StaffID, "name": tok.Name},
	}); err != nil {
		return fmt.Errorf("audit api token revoked: %w", err)
	}
	return nil
}

// RevokeAllForStaff revokes every token staffID owns, recording each, for a
// member who is deactivated: reactivating them brings none back.
func (s *APITokenService) RevokeAllForStaff(ctx context.Context, tx pgx.Tx, staffID uuid.UUID, actor Actor) error {
	ids, err := s.tokens.RevokeAllForStaff(ctx, tx, staffID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.audit.Record(ctx, tx, audit.AuditEntry{
			ActorType:    actor.Type,
			ActorID:      actor.ID,
			ActorName:    actor.Name,
			Action:       audit.AuditAPITokenRevoked,
			ResourceType: "api_token",
			ResourceID:   id,
			Metadata:     map[string]any{"staff_id": staffID, "reason": "owner_deactivated"},
		}); err != nil {
			return fmt.Errorf("audit api token revoked: %w", err)
		}
	}
	return nil
}
