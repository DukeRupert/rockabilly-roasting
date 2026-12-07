package app_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// Personal access tokens belong to a staff member (docs/hiri-api-plan.md,
// step 2). A token is presented as hiri_pat_<id>_<secret>; only the
// secret's hash is stored, and every way a token can fail to authenticate
// is the same error, so a caller learns nothing about which part was wrong.

func newAPITokenService() *app.APITokenService {
	return app.NewAPITokenService(store.NewAPITokenStore(), store.NewStaffStore(), audit.NewAuditWriter())
}

// staffWithRole commits nothing: it adds a staff member of role to tx and
// returns them as the service sees them.
func staffWithRole(t *testing.T, tx pgx.Tx, role domain.StaffRole) *domain.Staff {
	t.Helper()
	ctx := context.Background()
	id := testutil.CreateStaff(t, tx)
	_, err := tx.Exec(ctx, `UPDATE staff SET role = $2 WHERE id = $1`, id, string(role))
	require.NoError(t, err)
	s, err := store.NewStaffStore().GetByID(ctx, tx, id)
	require.NoError(t, err)
	return s
}

func actorFor(s *domain.Staff) app.Actor {
	return app.Actor{Type: domain.AuditActorTypeStaff, ID: &s.ID, Name: s.Name}
}

func createToken(t *testing.T, tx pgx.Tx, svc *app.APITokenService, owner *domain.Staff, scopes ...string) (*domain.APIToken, string) {
	t.Helper()
	if len(scopes) == 0 {
		scopes = []string{auth.PermViewOrders}
	}
	tok, raw, err := svc.Create(context.Background(), tx, owner, "laptop", scopes,
		time.Now().Add(app.DefaultAPITokenLifetime), actorFor(owner))
	require.NoError(t, err)
	return tok, raw
}

func TestAPITokenCreate_ReturnsATokenThatAuthenticates(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	owner := staffWithRole(t, tx, domain.StaffRoleAdmin)

	tok, raw, err := svc.Create(ctx, tx, owner, "  agent laptop  ",
		[]string{auth.PermViewProducts, auth.PermViewOrders, auth.PermViewOrders},
		time.Now().Add(30*24*time.Hour), actorFor(owner))
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(raw, "hiri_pat_"))
	assert.Equal(t, owner.ID, tok.StaffID)
	assert.Equal(t, "agent laptop", tok.Name, "trimmed")
	assert.Equal(t, []string{auth.PermViewOrders, auth.PermViewProducts}, tok.Scopes, "sorted, each once")
	assert.Nil(t, tok.RevokedAt)
	assert.Nil(t, tok.LastUsedAt)

	got, staff, err := svc.Authenticate(ctx, tx, raw, "203.0.113.7")
	require.NoError(t, err)
	assert.Equal(t, tok.ID, got.ID)
	assert.Equal(t, owner.ID, staff.ID)
	assert.Equal(t, domain.StaffRoleAdmin, staff.Role)

	var stored string
	require.NoError(t, tx.QueryRow(ctx, `SELECT secret_hash FROM api_tokens WHERE id = $1`, tok.ID).Scan(&stored))
	_, secret, err := auth.ParseAPIToken(raw)
	require.NoError(t, err)
	assert.Equal(t, auth.HashAPITokenSecret(secret), stored, "the hash is stored")
	assert.NotContains(t, stored, secret, "never the secret")
}

func TestAPITokenAuthenticate_EveryFailureIsTheSameError(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()

	expectInvalid := func(name, raw string) {
		t.Helper()
		tok, staff, err := svc.Authenticate(ctx, tx, raw, "203.0.113.7")
		assert.ErrorIs(t, err, app.ErrAPITokenInvalid, name)
		assert.Nil(t, tok, name)
		assert.Nil(t, staff, name)
	}

	owner := staffWithRole(t, tx, domain.StaffRoleAdmin)
	tok, raw := createToken(t, tx, svc, owner)
	id, _, err := auth.ParseAPIToken(raw)
	require.NoError(t, err)

	other, err := auth.NewAPITokenSecret()
	require.NoError(t, err)
	expectInvalid("wrong secret", auth.FormatAPIToken(id, other))
	expectInvalid("unknown id", auth.FormatAPIToken(uuid.New(), other))
	expectInvalid("malformed", "hiri_pat_not-a-token")
	expectInvalid("empty", "")

	expired, expiredRaw := createToken(t, tx, svc, owner)
	_, err = tx.Exec(ctx, `UPDATE api_tokens SET created_at = now() - interval '2 days', expires_at = now() - interval '1 second' WHERE id = $1`, expired.ID)
	require.NoError(t, err)
	expectInvalid("expired", expiredRaw)

	revoked, revokedRaw := createToken(t, tx, svc, owner)
	require.NoError(t, svc.Revoke(ctx, tx, revoked.ID, actorFor(owner)))
	expectInvalid("revoked", revokedRaw)

	// The owner is switched off without the service, so their tokens are not
	// revoked and only the owner check can refuse this one.
	_, err = tx.Exec(ctx, `UPDATE staff SET is_active = false WHERE id = $1`, owner.ID)
	require.NoError(t, err)
	expectInvalid("inactive owner", raw)

	_, err = tx.Exec(ctx, `UPDATE staff SET is_active = true WHERE id = $1`, owner.ID)
	require.NoError(t, err)
	_, _, err = svc.Authenticate(ctx, tx, raw, "203.0.113.7")
	require.NoError(t, err, "the same token authenticates once the owner is back")
	assert.NotEqual(t, tok.ID, expired.ID)
}

// A scope must be one of the owner's own permissions, and a token needs at
// least one.
func TestAPITokenCreate_ScopesAreTheOwnersPermissions(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	support := staffWithRole(t, tx, domain.StaffRoleSupport)
	at := time.Now().Add(time.Hour)

	_, _, err := svc.Create(ctx, tx, support, "t", []string{auth.PermViewOrders, auth.PermIssueRefunds}, at, actorFor(support))
	assert.ErrorIs(t, err, app.ErrAPITokenScopeNotHeld, "support cannot refund")

	_, _, err = svc.Create(ctx, tx, support, "t", []string{"orders:everything"}, at, actorFor(support))
	assert.ErrorIs(t, err, app.ErrAPITokenScopeNotHeld, "no such permission")

	_, _, err = svc.Create(ctx, tx, support, "t", nil, at, actorFor(support))
	assert.ErrorIs(t, err, app.ErrAPITokenScopesRequired)

	_, _, err = svc.Create(ctx, tx, support, "t", []string{auth.PermViewOrders, auth.PermViewCustomers}, at, actorFor(support))
	assert.NoError(t, err, "support's own permissions")
}

func TestAPITokenCreate_Refusals(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	owner := staffWithRole(t, tx, domain.StaffRoleAdmin)
	someoneElse := staffWithRole(t, tx, domain.StaffRoleAdmin)
	scopes := []string{auth.PermViewOrders}
	soon := time.Now().Add(time.Hour)

	_, _, err := svc.Create(ctx, tx, owner, "t", scopes, time.Now().Add(app.MaxAPITokenLifetime+time.Hour), actorFor(owner))
	assert.ErrorIs(t, err, app.ErrAPITokenExpiry, "past the maximum")

	_, _, err = svc.Create(ctx, tx, owner, "t", scopes, time.Now().Add(-time.Minute), actorFor(owner))
	assert.ErrorIs(t, err, app.ErrAPITokenExpiry, "already over")

	_, _, err = svc.Create(ctx, tx, owner, "t", scopes, time.Time{}, actorFor(owner))
	assert.ErrorIs(t, err, app.ErrAPITokenExpiry, "no expiry")

	_, _, err = svc.Create(ctx, tx, owner, "  ", scopes, soon, actorFor(owner))
	assert.ErrorIs(t, err, app.ErrAPITokenNameRequired)

	_, _, err = svc.Create(ctx, tx, owner, strings.Repeat("n", 101), scopes, soon, actorFor(owner))
	assert.ErrorIs(t, err, app.ErrAPITokenNameTooLong)

	_, _, err = svc.Create(ctx, tx, owner, "t", scopes, soon, actorFor(someoneElse))
	assert.ErrorIs(t, err, app.ErrAPITokenNotOwner, "a member makes tokens only for themselves")

	_, err = tx.Exec(ctx, `UPDATE staff SET is_active = false WHERE id = $1`, owner.ID)
	require.NoError(t, err)
	owner.IsActive = false
	_, _, err = svc.Create(ctx, tx, owner, "t", scopes, soon, actorFor(owner))
	assert.ErrorIs(t, err, app.ErrStaffInactive)

	_, _, err = svc.Create(ctx, tx, someoneElse, "t", scopes, time.Now().Add(app.MaxAPITokenLifetime-time.Minute), actorFor(someoneElse))
	assert.NoError(t, err, "just inside the maximum")
}

// last_used_at moves at most once a minute, so a busy token costs one write
// a minute rather than one a request.
func TestAPITokenAuthenticate_LastUsedMovesAtMostOnceAMinute(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	owner := staffWithRole(t, tx, domain.StaffRoleAdmin)
	tok, raw := createToken(t, tx, svc, owner)

	lastUsed := func() (*time.Time, *string) {
		var at *time.Time
		var ip *string
		require.NoError(t, tx.QueryRow(ctx, `SELECT last_used_at, last_used_ip FROM api_tokens WHERE id = $1`, tok.ID).Scan(&at, &ip))
		return at, ip
	}

	_, _, err := svc.Authenticate(ctx, tx, raw, "203.0.113.7")
	require.NoError(t, err)
	first, ip := lastUsed()
	require.NotNil(t, first, "the first use is recorded")
	assert.Equal(t, "203.0.113.7", *ip)

	_, err = tx.Exec(ctx, `UPDATE api_tokens SET last_used_at = now() - interval '30 seconds' WHERE id = $1`, tok.ID)
	require.NoError(t, err)
	_, _, err = svc.Authenticate(ctx, tx, raw, "198.51.100.9")
	require.NoError(t, err)
	recent, ip := lastUsed()
	assert.WithinDuration(t, first.Add(-30*time.Second), *recent, time.Second, "inside the minute: not moved")
	assert.Equal(t, "203.0.113.7", *ip)

	_, err = tx.Exec(ctx, `UPDATE api_tokens SET last_used_at = now() - interval '61 seconds' WHERE id = $1`, tok.ID)
	require.NoError(t, err)
	_, _, err = svc.Authenticate(ctx, tx, raw, "198.51.100.9")
	require.NoError(t, err)
	moved, ip := lastUsed()
	assert.WithinDuration(t, *first, *moved, time.Second, "past the minute: moved to now")
	assert.Equal(t, "198.51.100.9", *ip)
}

// Deactivating a member revokes every token they own, in the same
// transaction, so reactivating them brings none back.
func TestStaffDeactivate_RevokesTheirTokens(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	tokens := newAPITokenService()
	staff := newStaffService()
	ctx := context.Background()
	admin := staffWithRole(t, tx, domain.StaffRoleAdmin)
	member := staffWithRole(t, tx, domain.StaffRoleAdmin)
	_, raw1 := createToken(t, tx, tokens, member)
	_, raw2 := createToken(t, tx, tokens, member)
	_, adminRaw := createToken(t, tx, tokens, admin)

	require.NoError(t, staff.SetActive(ctx, tx, member.ID, false, actorFor(admin)))
	require.NoError(t, staff.SetActive(ctx, tx, member.ID, true, actorFor(admin)))

	for _, raw := range []string{raw1, raw2} {
		_, _, err := tokens.Authenticate(ctx, tx, raw, "203.0.113.7")
		assert.ErrorIs(t, err, app.ErrAPITokenInvalid, "revoked on deactivation, not revived")
	}
	_, _, err := tokens.Authenticate(ctx, tx, adminRaw, "203.0.113.7")
	assert.NoError(t, err, "another member's token is untouched")

	list, err := tokens.ListForStaff(ctx, tx, []uuid.UUID{member.ID})
	require.NoError(t, err)
	require.Len(t, list, 2)
	for _, tok := range list {
		assert.NotNil(t, tok.RevokedAt)
		testutil.LastAuditEntryWithAction(t, tx, "api_token", tok.ID, audit.AuditAPITokenRevoked)
	}
}

// A member revokes their own tokens. Another's is not found, as if it did not
// exist; revoking twice is not an error.
func TestAPITokenRevoke(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	owner := staffWithRole(t, tx, domain.StaffRoleAdmin)
	other := staffWithRole(t, tx, domain.StaffRoleAdmin)
	tok, _ := createToken(t, tx, svc, owner)

	assert.ErrorIs(t, svc.Revoke(ctx, tx, tok.ID, actorFor(other)), app.ErrAPITokenNotFound)
	assert.ErrorIs(t, svc.Revoke(ctx, tx, uuid.New(), actorFor(owner)), app.ErrAPITokenNotFound)

	require.NoError(t, svc.Revoke(ctx, tx, tok.ID, actorFor(owner)))
	require.NoError(t, svc.Revoke(ctx, tx, tok.ID, actorFor(owner)), "again: already revoked")

	var revocations int
	require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE resource_id = $1 AND action = $2`,
		tok.ID, audit.AuditAPITokenRevoked).Scan(&revocations))
	assert.Equal(t, 1, revocations, "revoked once, recorded once")
}

func TestAPITokenListForStaff_OnlyTheirsNewestFirst(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	owner := staffWithRole(t, tx, domain.StaffRoleAdmin)
	other := staffWithRole(t, tx, domain.StaffRoleAdmin)
	older, _ := createToken(t, tx, svc, owner)
	_, err := tx.Exec(ctx, `UPDATE api_tokens SET created_at = now() - interval '1 day' WHERE id = $1`, older.ID)
	require.NoError(t, err)
	newer, _ := createToken(t, tx, svc, owner)
	createToken(t, tx, svc, other)

	list, err := svc.ListForStaff(ctx, tx, []uuid.UUID{owner.ID})
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, newer.ID, list[0].ID)
	assert.Equal(t, older.ID, list[1].ID)
}

// Create and revoke are audited as the member, and nothing in the record
// holds the token, its secret or the secret's hash.
func TestAPIToken_AuditHoldsNoSecret(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	owner := staffWithRole(t, tx, domain.StaffRoleAdmin)
	tok, raw := createToken(t, tx, svc, owner)
	require.NoError(t, svc.Revoke(ctx, tx, tok.ID, actorFor(owner)))
	_, secret, err := auth.ParseAPIToken(raw)
	require.NoError(t, err)

	created := testutil.LastAuditEntryWithAction(t, tx, "api_token", tok.ID, audit.AuditAPITokenCreated)
	testutil.LastAuditEntryWithAction(t, tx, "api_token", tok.ID, audit.AuditAPITokenRevoked)
	assert.Contains(t, string(created.AfterSnapshot), "laptop", "the snapshot describes the token")

	rows, err := tx.Query(ctx, `SELECT coalesce(after_snapshot::text, ''), coalesce(metadata::text, ''), actor_id FROM audit_log WHERE resource_id = $1`, tok.ID)
	require.NoError(t, err)
	defer rows.Close()
	n := 0
	for rows.Next() {
		var after, meta string
		var actorID *uuid.UUID
		require.NoError(t, rows.Scan(&after, &meta, &actorID))
		n++
		for _, s := range []string{raw, secret, auth.HashAPITokenSecret(secret)} {
			assert.NotContains(t, after, s)
			assert.NotContains(t, meta, s)
		}
		require.NotNil(t, actorID)
		assert.Equal(t, owner.ID, *actorID, "audited as the member")
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, 2, n)
}
