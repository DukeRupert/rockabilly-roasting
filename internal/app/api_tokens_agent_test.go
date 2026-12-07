package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/testutil"
)

// An agent account cannot sign in to make its own token, so an admin makes
// and revokes them. Nobody makes or revokes a token for another person.
func TestAPIToken_AnAdminManagesAnAgentsTokens(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	svc := newAPITokenService()
	ctx := context.Background()
	admin := staffWithRole(t, tx, domain.StaffRoleAdmin)
	agent := staffWithRole(t, tx, domain.StaffRoleAgent)
	person := staffWithRole(t, tx, domain.StaffRoleFulfillment)

	tok, raw, err := svc.Create(ctx, tx, agent, "shop computer",
		[]string{auth.PermViewOrders, auth.PermSyncInvoices}, time.Now().Add(365*24*time.Hour), actorFor(admin))
	require.NoError(t, err)
	assert.Equal(t, agent.ID, tok.StaffID)

	_, owner, err := svc.Authenticate(ctx, tx, raw, "203.0.113.7")
	require.NoError(t, err)
	assert.Equal(t, domain.StaffRoleAgent, owner.Role)

	_, _, err = svc.Create(ctx, tx, person, "theirs", []string{auth.PermViewOrders},
		time.Now().Add(24*time.Hour), actorFor(admin))
	assert.ErrorIs(t, err, app.ErrAPITokenNotOwner, "not for another person")

	_, _, err = svc.Create(ctx, tx, agent, "too much", []string{auth.PermIssueRefunds},
		time.Now().Add(24*time.Hour), actorFor(admin))
	assert.ErrorIs(t, err, app.ErrAPITokenScopeNotHeld, "an agent's token holds only the agent role's grants")

	personTok, _ := createToken(t, tx, svc, person)
	assert.ErrorIs(t, svc.Revoke(ctx, tx, personTok.ID, actorFor(admin)), app.ErrAPITokenNotFound,
		"another person's token is not the admin's to revoke")

	require.NoError(t, svc.Revoke(ctx, tx, tok.ID, actorFor(admin)))
	_, _, err = svc.Authenticate(ctx, tx, raw, "203.0.113.7")
	assert.ErrorIs(t, err, app.ErrAPITokenInvalid)
}

// The agent role's grants: what the shop computer's agent needs, and none of
// money, catalog edits, customers or job retries.
func TestAgentRole_Grants(t *testing.T) {
	has := func(p string) bool { return auth.HasPermission(domain.StaffRoleAgent, p) }
	for _, p := range []string{
		auth.PermViewOrders, auth.PermUpdateFulfillment, auth.PermViewProducts,
		auth.PermViewAudit, auth.PermViewJobs, auth.PermViewInvoices, auth.PermSyncInvoices,
	} {
		assert.True(t, has(p), p)
	}
	for _, p := range []string{
		auth.PermIssueRefunds, auth.PermManageProducts, auth.PermManagePricing,
		auth.PermViewCustomers, auth.PermEditCustomers, auth.PermManageStaff,
		auth.PermManageSystem, auth.PermCreateDraftOrders,
	} {
		assert.False(t, has(p), p)
	}
}

// An agent account never signs in and is never sent a way to set a password.
func TestAgent_CannotSignIn(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := context.Background()
	agent := staffWithRole(t, tx, domain.StaffRoleAgent)

	// Even with a password somehow set, sign-in says no. A person with the
	// same password gets in, so the refusal is the role's, not the hash's.
	person := staffWithRole(t, tx, domain.StaffRoleFulfillment)
	hash, err := bcrypt.GenerateFromPassword([]byte("the-same-password"), bcrypt.MinCost)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE staff SET password_hash = $1 WHERE id = ANY($2)`, string(hash), []any{agent.ID, person.ID})
	require.NoError(t, err)
	authSvc := newAuthService()
	_, _, err = authSvc.StaffLogin(ctx, tx, person.Email, "the-same-password", nil, nil)
	require.NoError(t, err, "control: a person with this password signs in")
	_, _, err = authSvc.StaffLogin(ctx, tx, agent.Email, "the-same-password", nil, nil)
	assert.ErrorIs(t, err, app.ErrInvalidCredentials)

	_, err = authSvc.CreateStaffInviteToken(ctx, tx, agent.ID)
	assert.ErrorIs(t, err, app.ErrStaffIsAgent)
}

// A person's account never becomes an agent's, nor the other way round.
func TestAgent_RoleIsFixed(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := context.Background()
	staff := newStaffService()
	admin := staffWithRole(t, tx, domain.StaffRoleAdmin)
	agent := staffWithRole(t, tx, domain.StaffRoleAgent)
	person := staffWithRole(t, tx, domain.StaffRoleSupport)

	assert.ErrorIs(t, staff.ChangeRole(ctx, tx, agent.ID, domain.StaffRoleAdmin, actorFor(admin)), app.ErrAgentRoleFixed)
	assert.ErrorIs(t, staff.ChangeRole(ctx, tx, person.ID, domain.StaffRoleAgent, actorFor(admin)), app.ErrAgentRoleFixed)
	require.NoError(t, staff.ChangeRole(ctx, tx, person.ID, domain.StaffRoleFulfillment, actorFor(admin)))
}
