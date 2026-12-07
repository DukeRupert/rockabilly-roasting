package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

// Can is the role and, for a token, its scopes too: a token never reaches
// past its owner's role, and a scope the role lacks grants nothing.
func TestCan(t *testing.T) {
	as := func(role domain.StaffRole) context.Context {
		return WithStaff(context.Background(), &domain.Staff{Role: role})
	}

	assert.False(t, Can(context.Background(), PermViewOrders), "nobody signed in")
	assert.True(t, Can(as(domain.StaffRoleFulfillment), PermUpdateFulfillment), "session: the role decides")
	assert.False(t, Can(as(domain.StaffRoleCatalog), PermUpdateFulfillment))

	scoped := WithAPIToken(as(domain.StaffRoleAdmin), APIToken{Scopes: []string{PermViewOrders}})
	assert.True(t, Can(scoped, PermViewOrders))
	assert.False(t, Can(scoped, PermIssueRefunds), "the role holds it, the token does not")

	overreach := WithAPIToken(as(domain.StaffRoleCatalog), APIToken{Scopes: []string{PermIssueRefunds}})
	assert.False(t, Can(overreach, PermIssueRefunds), "the token holds it, the role does not")
}

func TestPermissionsFor(t *testing.T) {
	perms := PermissionsFor(domain.StaffRoleFulfillment)
	assert.IsIncreasing(t, perms)
	for _, p := range perms {
		assert.True(t, HasPermission(domain.StaffRoleFulfillment, p))
	}
	assert.Empty(t, PermissionsFor("nobody"))
}
