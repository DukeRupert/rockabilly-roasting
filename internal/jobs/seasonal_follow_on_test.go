package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

var riverMigrateOnce sync.Once

// insertOnlyRiver is a River client over the test database that only inserts,
// for a worker that enqueues in its own transactions. River's tables are not
// in the goose migrations; they are migrated here once, as cmd/server does.
func insertOnlyRiver(t *testing.T) *river.Client[pgx.Tx] {
	t.Helper()
	pool := testPool(t)
	riverMigrateOnce.Do(func() {
		migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
		require.NoError(t, err)
		_, err = migrator.Migrate(context.Background(), rivermigrate.DirectionUp, nil)
		require.NoError(t, err)
	})
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	require.NoError(t, err)
	return client
}

// archivedSeasonal commits a seasonal coffee (is-seasonal set), archived, with a whole bean 12oz
// and a follow-on coffee with the same; and two subscribers on the seasonal
// one: the first not due, the second due an hour ago. Returns the product, the
// follow-on's variant, and the two subscriptions.
func archivedSeasonal(t *testing.T) (product uuid.UUID, target uuid.UUID, later, due uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	pool := testPool(t)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck

	wholeBean := func(productID uuid.UUID) uuid.UUID {
		v := testutil.CreateVariant(t, tx, productID)
		testutil.SetBasePriceForVariant(t, tx, v.ID, 1800, "USD")
		for i, opt := range [][2]string{{"grind", "whole bean"}, {"weight", "12oz"}} {
			var optionID, valueID uuid.UUID
			require.NoError(t, tx.QueryRow(ctx, `INSERT INTO product_options (product_id, name, position) VALUES ($1, $2, $3) RETURNING id`, productID, opt[0], i).Scan(&optionID))
			require.NoError(t, tx.QueryRow(ctx, `INSERT INTO product_option_values (product_option_id, value, position) VALUES ($1, $2, 0) RETURNING id`, optionID, opt[1]).Scan(&valueID))
			_, err := tx.Exec(ctx, `INSERT INTO variant_option_values (variant_id, product_option_value_id) VALUES ($1, $2)`, v.ID, valueID)
			require.NoError(t, err)
		}
		return v.ID
	}
	seasonal := testutil.CreateProduct(t, tx)
	followOn := testutil.CreateProduct(t, tx)
	from := wholeBean(seasonal.ID)
	target = wholeBean(followOn.ID)
	_, err = tx.Exec(ctx, `UPDATE products SET subscribable = true, status = 'active' WHERE id = $1`, followOn.ID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE products SET subscribable = true, status = 'archived', follow_on_product_id = $2 WHERE id = $1`, seasonal.ID, followOn.ID)
	require.NoError(t, err)
	var setID, keyID uuid.UUID
	slug := "profile-" + uuid.NewString()[:8]
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO attribute_sets (name, slug) VALUES ($1, $1) RETURNING id`, slug).Scan(&setID))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO attribute_keys (attribute_set_id, name, slug, value_type) VALUES ($1, 'is seasonal', 'is-seasonal', 'boolean') RETURNING id`, setID).Scan(&keyID))
	_, err = tx.Exec(ctx, `INSERT INTO product_attribute_values (product_id, attribute_key_id, value) VALUES ($1, $2, 'true')`, seasonal.ID, keyID)
	require.NoError(t, err)

	subs := store.NewSubscriptionStore(nil)
	customer := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, customer.ID)
	plan, err := subs.CreatePlan(ctx, tx, store.CreatePlanParams{
		Name: "Monthly", Interval: domain.SubscriptionIntervalEvery30Days, IntervalCount: 1, IsActive: true,
	})
	require.NoError(t, err)
	create := func(next time.Time) uuid.UUID {
		sub, err := subs.Create(ctx, tx, store.CreateSubscriptionParams{
			CustomerID: customer.ID, PlanID: plan.ID, VariantID: from, Quantity: 1,
			Status: domain.SubscriptionStatusActive, ShippingAddressID: addr.ID,
			CurrentPeriodStart: next.AddDate(0, 0, -30), CurrentPeriodEnd: next, NextOrderAt: next,
		})
		require.NoError(t, err)
		return sub.ID
	}
	later = create(time.Now().AddDate(0, 0, 10))
	due = create(time.Now().Add(-time.Hour))
	require.NoError(t, tx.Commit(ctx))
	return seasonal.ID, target, later, due
}

func variantOf(t *testing.T, id uuid.UUID) uuid.UUID {
	t.Helper()
	var v uuid.UUID
	require.NoError(t, testPool(t).QueryRow(context.Background(), `SELECT variant_id FROM subscriptions WHERE id = $1`, id).Scan(&v))
	return v
}

// changeEmails returns the follow-on change-email jobs queued for a subscription.
func changeEmails(t *testing.T, subID uuid.UUID) []jobs.SubscriptionChangedArgs {
	t.Helper()
	rows, err := testPool(t).Query(context.Background(),
		`SELECT args FROM river_job WHERE kind = 'email:subscription_changed' AND args->>'subscription_id' = $1`, subID.String())
	require.NoError(t, err)
	defer rows.Close()
	var out []jobs.SubscriptionChangedArgs
	for rows.Next() {
		var raw []byte
		require.NoError(t, rows.Scan(&raw))
		var a jobs.SubscriptionChangedArgs
		require.NoError(t, json.Unmarshal(raw, &a))
		out = append(out, a)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestSeasonalFollowOnWorker(t *testing.T) {
	ctx := context.Background()
	subs := app.NewSubscriptionService(store.NewSubscriptionStore(nil), store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry()).
		WithCatalog(store.NewCatalogStore(), store.NewPricingStore())
	worker := jobs.NewSeasonalFollowOnWorker(subs, testPool(t), insertOnlyRiver(t))
	product, target, later, due := archivedSeasonal(t)
	job := &river.Job[jobs.SeasonalFollowOnArgs]{
		JobRow: &rivertype.JobRow{ID: 1, Attempt: 1},
		Args:   jobs.SeasonalFollowOnArgs{ProductID: product},
	}

	// First run: the subscriber not yet due moves and is told; the one whose
	// renewal is due waits, and the job snoozes for it.
	err := worker.Work(ctx, job)
	var snooze *rivertype.JobSnoozeError
	require.ErrorAs(t, err, &snooze)
	assert.Equal(t, target, variantOf(t, later))
	assert.NotEqual(t, target, variantOf(t, due))
	sent := changeEmails(t, later)
	require.Len(t, sent, 1)
	assert.True(t, sent[0].FollowOn)
	require.NotNil(t, sent[0].NewVariantID)
	assert.Equal(t, target, *sent[0].NewVariantID)
	assert.Empty(t, changeEmails(t, due))

	// The renewal settles and moves its date on; the next run takes it, and
	// leaves the one already moved alone.
	_, err = testPool(t).Exec(ctx, `UPDATE subscriptions SET next_order_at = now() + interval '30 days' WHERE id = $1`, due)
	require.NoError(t, err)
	require.NoError(t, worker.Work(ctx, job))
	assert.Equal(t, target, variantOf(t, due))
	assert.Len(t, changeEmails(t, due), 1)
	assert.Len(t, changeEmails(t, later), 1, "one email per subscriber, however often the job runs")
}

// The job is queued once per product while one is waiting, but again after
// it finished: a coffee back for another season moves its new subscribers.
func TestSeasonalFollowOnArgs_UniqueWhileQueued(t *testing.T) {
	opts := jobs.SeasonalFollowOnArgs{}.InsertOpts()
	assert.True(t, opts.UniqueOpts.ByArgs)
	assert.Contains(t, opts.UniqueOpts.ByState, rivertype.JobStateScheduled, "a snoozed job is scheduled")
	assert.NotContains(t, opts.UniqueOpts.ByState, rivertype.JobStateCompleted)
}

// One subscriber the follow-on can't take fails the job, so River retries it,
// but does not keep the others on the archived coffee.
func TestSeasonalFollowOnWorker_CarriesOnPastAFailure(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	subs := app.NewSubscriptionService(store.NewSubscriptionStore(nil), store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry()).
		WithCatalog(store.NewCatalogStore(), store.NewPricingStore())
	worker := jobs.NewSeasonalFollowOnWorker(subs, pool, insertOnlyRiver(t))
	product, target, later, due := archivedSeasonal(t)
	_, err := pool.Exec(ctx, `UPDATE subscriptions SET next_order_at = now() + interval '20 days' WHERE id = $1`, due)
	require.NoError(t, err)

	// A variant of the seasonal coffee with no grind or size: nothing on the
	// follow-on matches it.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	odd := testutil.CreateVariant(t, tx, product)
	testutil.SetBasePriceForVariant(t, tx, odd.ID, 1800, "USD")
	var stranded uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO subscriptions (customer_id, plan_id, variant_id, quantity, status, shipping_address_id,
		                           current_period_start, current_period_end, next_order_at)
		SELECT customer_id, plan_id, $2, 1, 'active', shipping_address_id,
		       current_period_start, current_period_end, next_order_at
		FROM subscriptions WHERE id = $1
		RETURNING id`, later, odd.ID).Scan(&stranded))
	require.NoError(t, tx.Commit(ctx))

	err = worker.Work(ctx, &river.Job[jobs.SeasonalFollowOnArgs]{
		JobRow: &rivertype.JobRow{ID: 2, Attempt: 1},
		Args:   jobs.SeasonalFollowOnArgs{ProductID: product},
	})
	require.Error(t, err)
	var snooze *rivertype.JobSnoozeError
	assert.False(t, errors.As(err, &snooze), "a failure retries; it is not a wait")
	assert.ErrorIs(t, err, app.ErrFollowOnUnmatched)
	assert.Equal(t, target, variantOf(t, later))
	assert.Equal(t, target, variantOf(t, due))
	assert.Equal(t, odd.ID, variantOf(t, stranded))
}
