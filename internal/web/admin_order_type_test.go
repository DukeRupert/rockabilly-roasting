package web

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// The order lists color a row as a subscription order from any of the three
// traces one can leave, and leave a one-time order alone.
func TestSubscriptionOrderFlags(t *testing.T) {
	ctx := context.Background()
	subs := store.NewSubscriptionStore(nil)
	svc := app.NewSubscriptionService(subs, store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry())

	tx := testutil.NewTestTx(t, testPool)
	customer := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, customer.ID)
	a := orderPageSubscription(t, tx, customer.ID, addr.ID)
	b := orderPageSubscription(t, tx, customer.ID, addr.ID)
	order := func() domain.Order { return *testutil.CreateOrder(t, tx, customer.ID, addr.ID, addr.ID) }

	stamped := order()
	stamped.SubscriptionID = &a.ID
	batched := order()
	now := time.Now()
	for _, id := range []uuid.UUID{a.ID, b.ID} {
		require.NoError(t, subs.CreateSubscriptionOrder(ctx, tx, id, batched.ID, now, now.AddDate(0, 0, 30)))
	}
	unpaidSignup := order()
	unpaidSignup.Metadata = map[string]any{"subscription_signup": true}
	oneTime := order()

	flags, err := svc.SubscriptionOrderFlags(ctx, tx, []domain.Order{stamped, batched, unpaidSignup, oneTime})
	require.NoError(t, err)
	assert.True(t, flags[stamped.ID], "stamped on the order")
	assert.True(t, flags[batched.ID], "linked only through subscription_orders")
	assert.True(t, flags[unpaidSignup.ID], "signup whose payment has not cleared")
	assert.False(t, flags[oneTime.ID], "one-time")

	none, err := svc.SubscriptionOrderFlags(ctx, tx, nil)
	require.NoError(t, err)
	assert.Empty(t, none)
}
