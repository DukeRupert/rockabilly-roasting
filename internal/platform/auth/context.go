package auth

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/dukerupert/hiri/internal/domain"
)

type contextKey string

const (
	customerKey     contextKey = "customer"
	customerUserKey contextKey = "customer_user"
	staffKey        contextKey = "staff"
)

// WithCustomer stores a customer in the context.
func WithCustomer(ctx context.Context, c *domain.Customer) context.Context {
	return context.WithValue(ctx, customerKey, c)
}

// CustomerFromContext retrieves the authenticated customer from context.
func CustomerFromContext(ctx context.Context) (*domain.Customer, bool) {
	c, ok := ctx.Value(customerKey).(*domain.Customer)
	return c, ok
}

// WithCustomerUser stores the acting additional login in the context. This is
// set ALONGSIDE WithCustomer, never instead of it: the customer is the account
// that owns the data, the customer user is the human who signed in. Data access
// must always scope by the customer; the customer user is for display and for
// naming the actor in audit records.
//
// Absent for the account's primary login, which has no customer_users row.
func WithCustomerUser(ctx context.Context, u *domain.CustomerUser) context.Context {
	return context.WithValue(ctx, customerUserKey, u)
}

// CustomerUserFromContext retrieves the acting additional login, if the request
// was authenticated as one. Returns false for the account's primary login.
func CustomerUserFromContext(ctx context.Context) (*domain.CustomerUser, bool) {
	u, ok := ctx.Value(customerUserKey).(*domain.CustomerUser)
	return u, ok
}

// WithStaff stores a staff member in the context.
func WithStaff(ctx context.Context, s *domain.Staff) context.Context {
	return context.WithValue(ctx, staffKey, s)
}

// StaffFromContext retrieves the authenticated staff member from context.
func StaffFromContext(ctx context.Context) (*domain.Staff, bool) {
	s, ok := ctx.Value(staffKey).(*domain.Staff)
	return s, ok
}

// APIToken is the token a request was authenticated with, as the request
// sees it: what it may do, never its secret. Set beside WithStaff, which
// holds its owner, by the API's gate; a session request carries none.
type APIToken struct {
	ID        uuid.UUID
	Name      string
	Scopes    []string
	ExpiresAt time.Time
}

// Allows reports whether the token's scopes include perm. The owner's role
// must hold it too; HasPermission asks that.
func (t APIToken) Allows(perm string) bool {
	return slices.Contains(t.Scopes, perm)
}

const apiTokenKey contextKey = "api_token"

// WithAPIToken stores the request's token in the context.
func WithAPIToken(ctx context.Context, t APIToken) context.Context {
	return context.WithValue(ctx, apiTokenKey, t)
}

// APITokenFromContext retrieves the request's token, if it was made with one.
func APITokenFromContext(ctx context.Context) (APIToken, bool) {
	t, ok := ctx.Value(apiTokenKey).(APIToken)
	return t, ok
}

// Can reports whether the request's staff member may use perm: their role
// holds it and, for a request made with a token, so do its scopes. The role
// is the one read for this request, so demoting a member narrows their
// tokens at once. The one question requirePermission and staffCan ask.
func Can(ctx context.Context, perm string) bool {
	staff, ok := StaffFromContext(ctx)
	if !ok || !HasPermission(staff.Role, perm) {
		return false
	}
	if t, ok := APITokenFromContext(ctx); ok && !t.Allows(perm) {
		return false
	}
	return true
}
