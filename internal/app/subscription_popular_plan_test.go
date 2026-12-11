package app_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// "Most members pick …" counts people, not subscriptions, and is only said
// over a majority.
func TestPopularPlan(t *testing.T) {
	ctx := context.Background()
	subs := newSubscriptionServiceWithCatalog()
	tx := testutil.NewTestTx(t, testPool)

	product := testutil.CreateProduct(t, tx)
	v1 := testutil.CreateVariant(t, tx, product.ID, testutil.WithSKU("POP-1"))
	v2 := testutil.CreateVariant(t, tx, product.ID, testutil.WithSKU("POP-2"))
	plan := func(name string, iv domain.SubscriptionInterval) domain.SubscriptionPlan {
		p, err := store.NewSubscriptionStore(nil).CreatePlan(ctx, tx, store.CreatePlanParams{Name: name, Interval: iv, IntervalCount: 1, DiscountPct: 10, IsActive: true})
		require.NoError(t, err)
		return *p
	}
	monthly := plan("Pop monthly", domain.SubscriptionIntervalEvery30Days)
	twoWeeks := plan("Pop two weeks", domain.SubscriptionIntervalEvery14Days)
	weekly := plan("Pop weekly", domain.SubscriptionIntervalEvery7Days)
	plans := []domain.SubscriptionPlan{twoWeeks, monthly, weekly}

	member := func(planID uuid.UUID, variants ...uuid.UUID) {
		c := testutil.CreateCustomer(t, tx)
		a := testutil.CreateAddress(t, tx, c.ID)
		for _, v := range variants {
			createTestSubscription(t, tx, c.ID, planID, v, a.ID)
		}
	}

	// Nobody subscribed: no favourite.
	id, majority, err := subs.PopularPlan(ctx, tx, plans)
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, id)
	assert.False(t, majority)

	// Monthly: one member with three coffees. Two weeks: two members.
	// Counted by subscription, monthly would win 3 to 2.
	v3 := testutil.CreateVariant(t, tx, product.ID, testutil.WithSKU("POP-3"))
	member(monthly.ID, v1.ID, v2.ID, v3.ID)
	member(twoWeeks.ID, v1.ID)
	member(twoWeeks.ID, v2.ID)
	id, majority, err = subs.PopularPlan(ctx, tx, plans)
	require.NoError(t, err)
	assert.Equal(t, twoWeeks.ID, id, "members, not subscriptions")
	assert.True(t, majority, "2 of 3 members")

	// Weekly: two members. Now 1, 2, 2 of 5: a favourite (the first of the
	// tied, in the order given) but not most.
	member(weekly.ID, v1.ID)
	member(weekly.ID, v2.ID)
	id, majority, err = subs.PopularPlan(ctx, tx, plans)
	require.NoError(t, err)
	assert.Equal(t, twoWeeks.ID, id)
	assert.False(t, majority, "2 of 5 members is not most")

	// Exactly half is not most: 2 of 4.
	_, majority, err = subs.PopularPlan(ctx, tx, []domain.SubscriptionPlan{twoWeeks, weekly})
	require.NoError(t, err)
	assert.False(t, majority, "2 of 4 members is half, not most")

	// Only the plans passed in count.
	id, majority, err = subs.PopularPlan(ctx, tx, []domain.SubscriptionPlan{monthly})
	require.NoError(t, err)
	assert.Equal(t, monthly.ID, id)
	assert.True(t, majority)
}
