package app_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// A seasonal coffee's follow-on: archiving refuses to strand its subscribers,
// and the move takes each one to the same grind and size of the follow-on.

// coffeeWithOptions is a subscribable, active product whose variants carry the
// given grind and weight options, each at cents. Option names and values are
// stored as given, so a test can vary their case.
func coffeeWithOptions(t *testing.T, tx pgx.Tx, cents int, grindName, weightName string, variants ...[2]string) (*domain.Product, []*domain.Variant) {
	t.Helper()
	ctx := context.Background()
	product := subscribableProduct(t, tx)
	var grindID, weightID uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO product_options (product_id, name, position) VALUES ($1, $2, 0) RETURNING id`, product.ID, grindName).Scan(&grindID))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO product_options (product_id, name, position) VALUES ($1, $2, 1) RETURNING id`, product.ID, weightName).Scan(&weightID))
	value := func(optionID uuid.UUID, v string) uuid.UUID {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM product_option_values WHERE product_option_id = $1 AND value = $2`, optionID, v).Scan(&id)
		if err == pgx.ErrNoRows {
			require.NoError(t, tx.QueryRow(ctx, `INSERT INTO product_option_values (product_option_id, value, position) VALUES ($1, $2, 0) RETURNING id`, optionID, v).Scan(&id))
			return id
		}
		require.NoError(t, err)
		return id
	}
	var out []*domain.Variant
	for _, gw := range variants {
		v := pricedVariant(t, tx, product.ID, cents)
		for _, valueID := range []uuid.UUID{value(grindID, gw[0]), value(weightID, gw[1])} {
			_, err := tx.Exec(ctx, `INSERT INTO variant_option_values (variant_id, product_option_value_id) VALUES ($1, $2)`, v.ID, valueID)
			require.NoError(t, err)
		}
		out = append(out, v)
	}
	return product, out
}

// markSeasonalProduct sets the is-seasonal attribute the way production stores it.
func markSeasonalProduct(t *testing.T, tx pgx.Tx, productID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	var setID, keyID uuid.UUID
	slug := "coffee-profile-" + uuid.NewString()[:8]
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO attribute_sets (name, slug) VALUES ($1, $1) RETURNING id`, slug).Scan(&setID))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO attribute_keys (attribute_set_id, name, slug, value_type) VALUES ($1, 'is seasonal', 'is-seasonal', 'boolean') RETURNING id`, setID).Scan(&keyID))
	_, err := tx.Exec(ctx, `INSERT INTO product_attribute_values (product_id, attribute_key_id, value) VALUES ($1, $2, 'true')`, productID, keyID)
	require.NoError(t, err)
}

func setFollowOn(t *testing.T, tx pgx.Tx, productID, followOnID uuid.UUID) {
	t.Helper()
	_, err := newCatalogService().UpdateProductFollowOn(context.Background(), tx, productID, &followOnID, testutil.TestActor())
	require.NoError(t, err)
}

func productStatus(t *testing.T, tx pgx.Tx, id uuid.UUID) domain.ProductStatus {
	t.Helper()
	var status string
	require.NoError(t, tx.QueryRow(context.Background(), `SELECT status FROM products WHERE id = $1`, id).Scan(&status))
	return domain.ProductStatus(status)
}

func activate(t *testing.T, tx pgx.Tx, ids ...uuid.UUID) {
	t.Helper()
	for _, id := range ids {
		_, err := tx.Exec(context.Background(), `UPDATE products SET status = 'active' WHERE id = $1`, id)
		require.NoError(t, err)
	}
}

// followOnFixture: a seasonal coffee (two grinds of 12oz at $19) with one
// subscriber on its whole bean, and a year-round coffee (the same two grinds
// plus a 3lb, at $18) to follow on.
type followOnFixture struct {
	seasonal, yearRound *domain.Product
	holWB, holDrip      *domain.Variant
	ctWB, ctDrip, ct3lb *domain.Variant
	sub                 *domain.Subscription
}

func newFollowOnFixture(t *testing.T, tx pgx.Tx) followOnFixture {
	t.Helper()
	f := followOnFixture{}
	var hol, ct []*domain.Variant
	f.seasonal, hol = coffeeWithOptions(t, tx, 1900, "grind", "weight", [2]string{"whole bean", "12oz"}, [2]string{"drip", "12oz"})
	f.yearRound, ct = coffeeWithOptions(t, tx, 1800, "Grind", "Weight", [2]string{"Drip", "12oz"}, [2]string{"Whole Bean", "12oz"}, [2]string{"Whole Bean", "3lb"})
	f.holWB, f.holDrip = hol[0], hol[1]
	f.ctDrip, f.ctWB, f.ct3lb = ct[0], ct[1], ct[2]
	activate(t, tx, f.seasonal.ID, f.yearRound.ID)
	markSeasonalProduct(t, tx, f.seasonal.ID)

	customer := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, customer.ID)
	plan := planEvery(t, tx, domain.SubscriptionIntervalEvery30Days)
	f.sub = createTestSubscription(t, tx, customer.ID, plan.ID, f.holWB.ID, addr.ID)
	return f
}

func TestArchiveSeasonal_FollowOnGuard(t *testing.T) {
	ctx := context.Background()
	actor := testutil.TestActor()
	catalog := newCatalogService()

	t.Run("a seasonal coffee with subscribers and no follow-on is not archived", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		_, err := catalog.UpdateProductStatus(ctx, tx, f.seasonal.ID, domain.ProductStatusArchived, actor)
		assert.ErrorIs(t, err, app.ErrSeasonalNeedsFollowOn)
	})

	t.Run("a year-round coffee with subscribers archives as before", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		_, err := catalog.UpdateProductStatus(ctx, tx, f.yearRound.ID, domain.ProductStatusArchived, actor)
		require.NoError(t, err)
		// Give the year-round coffee a subscriber and archive it too.
		_, err = tx.Exec(ctx, `UPDATE subscriptions SET variant_id = $2 WHERE id = $1`, f.sub.ID, f.ctWB.ID)
		require.NoError(t, err)
		activate(t, tx, f.yearRound.ID)
		_, err = catalog.UpdateProductStatus(ctx, tx, f.yearRound.ID, domain.ProductStatusArchived, actor)
		require.NoError(t, err, "only seasonal coffees need a follow-on")
	})

	t.Run("a seasonal coffee whose subscribers have all ended archives without one", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'cancelled', cancelled_at = now() WHERE id = $1`, f.sub.ID)
		require.NoError(t, err)
		_, err = catalog.UpdateProductStatus(ctx, tx, f.seasonal.ID, domain.ProductStatusArchived, actor)
		require.NoError(t, err)
	})

	t.Run("a follow-on missing a subscriber's grind and size is refused by name", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		_, err := tx.Exec(ctx, `UPDATE variants SET archived_at = now() WHERE id = $1`, f.ctWB.ID)
		require.NoError(t, err)
		setFollowOn(t, tx, f.seasonal.ID, f.yearRound.ID)

		_, err = catalog.UpdateProductStatus(ctx, tx, f.seasonal.ID, domain.ProductStatusArchived, actor)
		var unmatched *app.FollowOnUnmatchedError
		require.ErrorAs(t, err, &unmatched)
		assert.ErrorIs(t, err, app.ErrFollowOnUnmatched)
		assert.Equal(t, []string{f.holWB.SKU}, unmatched.SKUs)
		assert.Equal(t, domain.ProductStatusActive, productStatus(t, tx, f.seasonal.ID))
	})

	t.Run("a follow-on closed to subscriptions is refused", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		setFollowOn(t, tx, f.seasonal.ID, f.yearRound.ID)
		_, err := tx.Exec(ctx, `UPDATE products SET subscribable = false WHERE id = $1`, f.yearRound.ID)
		require.NoError(t, err)
		_, err = catalog.UpdateProductStatus(ctx, tx, f.seasonal.ID, domain.ProductStatusArchived, actor)
		assert.ErrorIs(t, err, app.ErrFollowOnNotSubscribable)
	})

	t.Run("a follow-on with every subscriber's grind and size archives", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		setFollowOn(t, tx, f.seasonal.ID, f.yearRound.ID)
		got, err := catalog.UpdateProductStatus(ctx, tx, f.seasonal.ID, domain.ProductStatusArchived, actor)
		require.NoError(t, err)
		assert.Equal(t, domain.ProductStatusArchived, got.Status)
		require.NotNil(t, got.FollowOnProductID)
		assert.Equal(t, f.yearRound.ID, *got.FollowOnProductID)
	})
}

func TestUpdateProductFollowOn(t *testing.T) {
	ctx := context.Background()
	actor := testutil.TestActor()
	catalog := newCatalogService()

	t.Run("not itself", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		_, err := catalog.UpdateProductFollowOn(ctx, tx, f.seasonal.ID, &f.seasonal.ID, actor)
		assert.ErrorIs(t, err, app.ErrFollowOnSelf)
	})

	t.Run("only on a seasonal coffee", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		_, err := catalog.UpdateProductFollowOn(ctx, tx, f.yearRound.ID, &f.seasonal.ID, actor)
		assert.ErrorIs(t, err, app.ErrFollowOnNotSeasonal, "the email tells subscribers it sold out for the season")
		got, err := catalog.UpdateProductFollowOn(ctx, tx, f.yearRound.ID, nil, actor)
		require.NoError(t, err, "clearing is always allowed")
		assert.Nil(t, got.FollowOnProductID)
	})

	t.Run("not an archived coffee", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		_, err := tx.Exec(ctx, `UPDATE products SET status = 'archived' WHERE id = $1`, f.yearRound.ID)
		require.NoError(t, err)
		_, err = catalog.UpdateProductFollowOn(ctx, tx, f.seasonal.ID, &f.yearRound.ID, actor)
		assert.ErrorIs(t, err, app.ErrFollowOnNotSubscribable)
	})

	t.Run("set, audited, and cleared", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := newFollowOnFixture(t, tx)
		got, err := catalog.UpdateProductFollowOn(ctx, tx, f.seasonal.ID, &f.yearRound.ID, actor)
		require.NoError(t, err)
		require.NotNil(t, got.FollowOnProductID)
		assert.Contains(t, auditActions(t, tx, f.seasonal.ID), audit.AuditProductUpdated)

		got, err = catalog.UpdateProductFollowOn(ctx, tx, f.seasonal.ID, nil, actor)
		require.NoError(t, err)
		assert.Nil(t, got.FollowOnProductID)
	})
}

func TestMoveToFollowOn(t *testing.T) {
	ctx := context.Background()
	actor := app.Actor{Type: domain.AuditActorTypeSystem, Name: "seasonal_follow_on_worker"}
	catalog := newCatalogService()
	subs := newSubscriptionServiceWithCatalog()

	archived := func(t *testing.T, tx pgx.Tx) followOnFixture {
		t.Helper()
		f := newFollowOnFixture(t, tx)
		setFollowOn(t, tx, f.seasonal.ID, f.yearRound.ID)
		_, err := catalog.UpdateProductStatus(ctx, tx, f.seasonal.ID, domain.ProductStatusArchived, testutil.TestActor())
		require.NoError(t, err)
		return f
	}

	t.Run("moves to the same grind and size, whatever the options' case, and audits it", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)

		ids, err := subs.FollowOnSubscriptions(ctx, tx, f.seasonal.ID)
		require.NoError(t, err)
		assert.Equal(t, []uuid.UUID{f.sub.ID}, ids)

		notice, err := subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, map[string]any{"river_job_id": 7})
		require.NoError(t, err)
		require.NotNil(t, notice)
		assert.True(t, notice.FollowOn)
		assert.Equal(t, f.holWB.ID, *notice.OldVariantID)
		assert.Equal(t, f.ctWB.ID, *notice.NewVariantID, "whole bean 12oz, not the 3lb or the drip")

		got := reread(t, tx, f.sub.ID)
		assert.Equal(t, f.ctWB.ID, got.VariantID)
		assert.True(t, got.NextOrderAt.Equal(f.sub.NextOrderAt), "the schedule is untouched")

		var meta map[string]any
		require.NoError(t, tx.QueryRow(ctx, `SELECT metadata FROM audit_log WHERE resource_id = $1 AND action = $2`,
			f.sub.ID, audit.AuditSubscriptionVariantChanged).Scan(&meta))
		assert.Equal(t, true, meta["seasonal_follow_on"])
		assert.EqualValues(t, 1900, meta["old_price"])
		assert.EqualValues(t, 1800, meta["new_price"])
		assert.EqualValues(t, 7, meta["river_job_id"])

		again, err := subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		require.NoError(t, err)
		assert.Nil(t, again, "a moved subscription is no longer on the product")
	})

	t.Run("waits on a renewal that is due", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET next_order_at = now() - interval '1 minute' WHERE id = $1`, f.sub.ID)
		require.NoError(t, err)

		_, err = subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		assert.ErrorIs(t, err, app.ErrSubscriptionRenewing)
		assert.Equal(t, f.holWB.ID, reread(t, tx, f.sub.ID).VariantID)
	})

	t.Run("waits on a past-due retry that is due", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'past_due', next_order_at = now() - interval '1 minute' WHERE id = $1`, f.sub.ID)
		require.NoError(t, err)
		_, err = subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		assert.ErrorIs(t, err, app.ErrSubscriptionRenewing)
	})

	t.Run("waits on any past-due subscription, whatever its date", func(t *testing.T) {
		// A Retry charges a past-due subscription early; one that timed out at
		// Stripe leaves no claim and next_order_at at the next rung, in the
		// future, while River waits to resend the same idempotency key.
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'past_due', next_order_at = now() + interval '2 days' WHERE id = $1`, f.sub.ID)
		require.NoError(t, err)
		_, err = subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		assert.ErrorIs(t, err, app.ErrSubscriptionRenewing)
		assert.Equal(t, f.holWB.ID, reread(t, tx, f.sub.ID).VariantID)
	})

	t.Run("waits on a renewal holding its claim, though not yet due", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET renewal_claimed_at = now() WHERE id = $1`, f.sub.ID)
		require.NoError(t, err)
		_, err = subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		assert.ErrorIs(t, err, app.ErrSubscriptionRenewing)
	})

	t.Run("moves no one once the coffee is no longer marked seasonal", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE product_attribute_values SET value = 'false' WHERE product_id = $1`, f.seasonal.ID)
		require.NoError(t, err)
		ids, err := subs.FollowOnSubscriptions(ctx, tx, f.seasonal.ID)
		require.NoError(t, err)
		assert.Empty(t, ids)
		notice, err := subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		require.NoError(t, err)
		assert.Nil(t, notice)
	})

	t.Run("moves a paused subscription whatever its stale date", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'paused', next_order_at = now() - interval '9 days' WHERE id = $1`, f.sub.ID)
		require.NoError(t, err)
		notice, err := subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		require.NoError(t, err)
		require.NotNil(t, notice)
		assert.Equal(t, f.ctWB.ID, reread(t, tx, f.sub.ID).VariantID)
	})

	t.Run("moves no one once the coffee is back on sale", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		activate(t, tx, f.seasonal.ID)

		ids, err := subs.FollowOnSubscriptions(ctx, tx, f.seasonal.ID)
		require.NoError(t, err)
		assert.Empty(t, ids)
		notice, err := subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		require.NoError(t, err)
		assert.Nil(t, notice)
		assert.Equal(t, f.holWB.ID, reread(t, tx, f.sub.ID).VariantID)
	})

	t.Run("leaves an ended subscription alone", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'cancelled', cancelled_at = now() WHERE id = $1`, f.sub.ID)
		require.NoError(t, err)
		notice, err := subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		require.NoError(t, err)
		assert.Nil(t, notice)
	})

	t.Run("refuses when the follow-on lost the grind since archiving", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		f := archived(t, tx)
		_, err := tx.Exec(ctx, `UPDATE variants SET archived_at = now() WHERE id = $1`, f.ctWB.ID)
		require.NoError(t, err)
		_, err = subs.MoveToFollowOn(ctx, tx, f.sub.ID, f.seasonal.ID, actor, nil)
		assert.ErrorIs(t, err, app.ErrFollowOnUnmatched)
		assert.Equal(t, f.holWB.ID, reread(t, tx, f.sub.ID).VariantID)
	})
}

func TestSendChangeEmail_FollowOn(t *testing.T) {
	ctx := context.Background()
	svc, sender := newConfirmEmailService(t)
	svc.WithCatalog(store.NewCatalogStore(), store.NewPricingStore())
	customer, addr := committedCustomer(t)

	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	suffix := uuid.NewString()[:8]
	old := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Holiday Blend "+suffix))
	oldV := pricedVariant(t, tx, old.ID, 1900)
	next := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Chop Top "+suffix))
	nextV := pricedVariant(t, tx, next.ID, 1800)
	plan, err := store.NewSubscriptionStore(nil).CreatePlan(ctx, tx, store.CreatePlanParams{
		Name: "Every 30 days " + suffix, Interval: domain.SubscriptionIntervalEvery30Days, IntervalCount: 1, DiscountPct: 10, IsActive: true,
	})
	require.NoError(t, err)
	sub := createTestSubscription(t, tx, customer.ID, plan.ID, nextV.ID, addr.ID)
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		for _, q := range []struct {
			sql string
			id  uuid.UUID
		}{
			{`DELETE FROM subscriptions WHERE id = $1`, sub.ID},
			{`DELETE FROM subscription_plans WHERE id = $1`, plan.ID},
			{`DELETE FROM variants WHERE id = $1`, oldV.ID},
			{`DELETE FROM variants WHERE id = $1`, nextV.ID},
			{`DELETE FROM products WHERE id = $1`, old.ID},
			{`DELETE FROM products WHERE id = $1`, next.ID},
		} {
			_, err := testPool.Exec(context.Background(), q.sql, q.id)
			assert.NoError(t, err, q.sql)
		}
	})

	require.NoError(t, svc.SendChangeEmail(ctx, testPool, app.SubscriptionChangeNotice{
		SubscriptionID: sub.ID, CustomerID: customer.ID, FollowOn: true,
		OldVariantID: &oldV.ID, NewVariantID: &nextV.ID,
	}))
	require.Len(t, sender.Sent, 1)
	msg := sender.Sent[0]
	assert.Equal(t, "Holiday Blend "+suffix+" has sold out: your subscription is now Chop Top "+suffix, msg.Subject)
	for _, body := range []string{msg.Text, msg.HTML} {
		assert.Contains(t, body, "has sold out for the season")
		assert.Contains(t, body, "Rather have a different coffee?")
		assert.NotContains(t, body, "Didn't mean to?", "the customer didn't make this change")
	}
	assert.Contains(t, msg.Text, "Coffee: Holiday Blend "+suffix+" -> Chop Top "+suffix)
	// $19.00 and $18.00 at the plan's 10% off.
	assert.Contains(t, msg.Text, "Price per bag: $17.10 -> $16.20")
}
