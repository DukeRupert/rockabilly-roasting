package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/testutil"
)

// /account/ lands a subscriber on their subscriptions, whatever state those
// are in, and everyone else on their orders. It used to land everyone on a
// name-and-email form.

func accountHomeAs(t *testing.T, d *Deps, customer *domain.Customer) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/account/", nil)
	r = r.WithContext(auth.WithCustomer(r.Context(), customer))
	w := httptest.NewRecorder()
	d.handleAccountHome(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	return w.Header().Get("Location")
}

func TestAccountHome_LandsOnSubscriptionsOrOrders(t *testing.T) {
	d := newAccountBoxDeps(t)

	t.Run("a subscriber lands on subscriptions", func(t *testing.T) {
		member := newManageWebFixture(t)
		assert.Equal(t, "/account/subscriptions", accountHomeAs(t, d, member.customer))
	})

	t.Run("so does one whose only subscription is cancelled", func(t *testing.T) {
		member := newManageWebFixture(t)
		_, err := testPool.Exec(context.Background(),
			`UPDATE subscriptions SET status = 'cancelled', cancelled_at = now() WHERE id = $1`, member.sub.ID)
		require.NoError(t, err)
		assert.Equal(t, "/account/subscriptions", accountHomeAs(t, d, member.customer))
	})

	t.Run("a customer with no subscriptions lands on orders", func(t *testing.T) {
		ctx := context.Background()
		tx, err := testPool.Begin(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx) //nolint:errcheck
		customer := testutil.CreateCustomer(t, tx)
		require.NoError(t, tx.Commit(ctx))

		assert.Equal(t, "/account/orders", accountHomeAs(t, d, customer))
	})
}

// The subscriptions page names where each box ships, read from the
// customer's own addresses.
func TestAccountSubscriptions_NamesTheShipToAddress(t *testing.T) {
	d := newAccountBoxDeps(t)
	member := newManageWebFixture(t)

	page := subscriptionsPageAs(t, d, member.customer)
	want := member.addr.Line1 + ", " + member.addr.City
	assert.Contains(t, page, want)
	assert.Contains(t, page, "Change address")
	assert.NotContains(t, page, member.addr.PostalCode, "the ZIP stays off the page")
}
