package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/platform/payments/paymentstest"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// The abandoned-order sweep must not cancel an order whose PaymentIntent can
// still be paid. A card intent nobody confirms stays payable until someone
// cancels it, and a shopper with an old checkout tab will pay it: money taken
// for an order that no longer exists. So the sweep cancels the intent first,
// and cancels the order only once the intent is known to be unpayable.
//
// These commit, like the rest of this package's database tests.

// abandoned commits a pending+awaiting order placed two days ago and linked to
// intentID ("" for none). It is cancelled again on cleanup so that one test's
// leftovers are not another's candidates.
func abandoned(t *testing.T, intentID string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	pool := testPool(t)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck

	customer := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, customer.ID)
	order := testutil.CreateOrder(t, tx, customer.ID, addr.ID, addr.ID,
		testutil.WithOrderStatus(domain.OrderStatusPending),
		testutil.WithPaymentStatus(domain.PaymentStatusAwaiting),
		testutil.WithPlacedAt(time.Now().Add(-48*time.Hour)))
	if intentID != "" {
		_, err = tx.Exec(ctx, `UPDATE orders SET stripe_payment_intent_id = $1 WHERE id = $2`, intentID, order.ID)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit(ctx))

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`UPDATE orders SET status = 'cancelled' WHERE id = $1 AND status = 'pending'`, order.ID)
	})
	return order.ID
}

func orderState(t *testing.T, id uuid.UUID) (status, payment string) {
	t.Helper()
	require.NoError(t, testPool(t).QueryRow(context.Background(),
		`SELECT status, payment_status FROM orders WHERE id = $1`, id).Scan(&status, &payment))
	return status, payment
}

func newSweep(t *testing.T, provider payments.Provider) *jobs.AbandonedOrderCleanupWorker {
	t.Helper()
	orders := app.NewOrderService(store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry())
	return jobs.NewAbandonedOrderCleanupWorker(orders, testPool(t), provider)
}

func runSweep(t *testing.T, w *jobs.AbandonedOrderCleanupWorker) {
	t.Helper()
	require.NoError(t, w.Work(context.Background(), nil))
}

func TestAbandonedOrderCleanup_CancelsTheIntentBeforeTheOrder(t *testing.T) {
	fake := paymentstest.New()
	piID := "pi_unpaid_" + uuid.NewString()
	fake.Seed(piID, payments.PaymentIntentStatusRequiresPaymentMethod)
	id := abandoned(t, piID)

	runSweep(t, newSweep(t, fake))

	status, _ := orderState(t, id)
	assert.Equal(t, "cancelled", status)
	assert.Equal(t, []string{piID}, fake.Canceled(), "the intent must be cancelled at Stripe, or an old tab can still pay it")

	// The late payment that used to succeed is now refused by Stripe.
	err := fake.CancelPaymentIntent(context.Background(), piID)
	require.Error(t, err)
}

func TestAbandonedOrderCleanup_LeavesOrdersWhosePaymentIsInFlightOrDone(t *testing.T) {
	tests := []struct {
		name   string
		status payments.PaymentIntentStatus
	}{
		{"succeeded: paid, never confirmed", payments.PaymentIntentStatusSucceeded},
		{"processing: Klarna settling", payments.PaymentIntentStatusProcessing},
		{"requires_capture", payments.PaymentIntentStatusRequiresCapture},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := paymentstest.New()
			piID := "pi_held_" + uuid.NewString()
			fake.Seed(piID, tt.status)
			id := abandoned(t, piID)

			runSweep(t, newSweep(t, fake))

			status, payment := orderState(t, id)
			assert.Equal(t, "pending", status, "an order with money in flight must not be cancelled")
			assert.Equal(t, "awaiting", payment)
			assert.Empty(t, fake.Canceled())
		})
	}
}

func TestAbandonedOrderCleanup_AlreadyCanceledIntentCancelsTheOrder(t *testing.T) {
	fake := paymentstest.New()
	piID := "pi_gone_" + uuid.NewString()
	fake.Seed(piID, payments.PaymentIntentStatusCanceled)
	id := abandoned(t, piID)

	runSweep(t, newSweep(t, fake))

	status, _ := orderState(t, id)
	assert.Equal(t, "cancelled", status)
	assert.Empty(t, fake.Canceled(), "nothing to cancel at Stripe, and cancelling twice is an error there")
}

func TestAbandonedOrderCleanup_StripeErrorsLeaveTheOrderForNextRun(t *testing.T) {
	t.Run("cannot read the intent", func(t *testing.T) {
		fake := paymentstest.New()
		piID := "pi_unreadable_" + uuid.NewString()
		fake.Seed(piID, payments.PaymentIntentStatusRequiresPaymentMethod)
		fake.GetErr = errors.New("stripe is down")
		id := abandoned(t, piID)

		runSweep(t, newSweep(t, fake))

		status, _ := orderState(t, id)
		assert.Equal(t, "pending", status)
		assert.Empty(t, fake.Canceled())

		// Next run, Stripe answers.
		fake.GetErr = nil
		runSweep(t, newSweep(t, fake))
		status, _ = orderState(t, id)
		assert.Equal(t, "cancelled", status)
	})

	t.Run("cannot cancel the intent", func(t *testing.T) {
		fake := paymentstest.New()
		piID := "pi_uncancellable_" + uuid.NewString()
		fake.Seed(piID, payments.PaymentIntentStatusRequiresPaymentMethod)
		fake.CancelErr = errors.New("stripe is down")
		id := abandoned(t, piID)

		runSweep(t, newSweep(t, fake))

		status, _ := orderState(t, id)
		assert.Equal(t, "pending", status, "an order whose intent is still payable must not be cancelled")
	})
}

// One order Stripe will not answer for must not stop the others, and must not
// be what the next run reads first.
func TestAbandonedOrderCleanup_OneBadOrderDoesNotBlockTheBatch(t *testing.T) {
	fake := paymentstest.New()
	processing := "pi_processing_" + uuid.NewString()
	unknown := "pi_unknown_" + uuid.NewString() // never seeded: Stripe errors
	good := "pi_good_" + uuid.NewString()
	fake.Seed(processing, payments.PaymentIntentStatusProcessing)
	fake.Seed(good, payments.PaymentIntentStatusRequiresPaymentMethod)
	stuckA := abandoned(t, processing)
	stuckB := abandoned(t, unknown)
	// Placed later than the two stuck ones, so it is behind them in the queue.
	goodID := abandoned(t, good)

	runSweep(t, newSweep(t, fake))

	for _, id := range []uuid.UUID{stuckA, stuckB} {
		status, _ := orderState(t, id)
		assert.Equal(t, "pending", status)
	}
	status, _ := orderState(t, goodID)
	assert.Equal(t, "cancelled", status)
}

// More stuck orders than one page must not hide the ones behind them.
func TestAbandonedOrderCleanup_StuckOrdersDoNotFillTheBatch(t *testing.T) {
	fake := paymentstest.New()
	for range 105 {
		piID := "pi_stuck_" + uuid.NewString()
		fake.Seed(piID, payments.PaymentIntentStatusProcessing)
		abandoned(t, piID)
	}
	good := "pi_behind_" + uuid.NewString()
	fake.Seed(good, payments.PaymentIntentStatusRequiresPaymentMethod)
	goodID := abandoned(t, good)

	runSweep(t, newSweep(t, fake))

	status, _ := orderState(t, goodID)
	assert.Equal(t, "cancelled", status, "a page of orders the sweep leaves alone must not starve the rest")
}

// The shopper pays between the sweep's read and its cancel. Stripe refuses the
// cancel; the sweep must notice the payment and leave the order, not cancel it.
func TestAbandonedOrderCleanup_PaymentLandingMidSweepKeepsTheOrder(t *testing.T) {
	fake := paymentstest.New()
	piID := "pi_race_" + uuid.NewString()
	fake.Seed(piID, payments.PaymentIntentStatusRequiresPaymentMethod)
	fake.OnCancel = func(id string) { fake.SetStatus(id, payments.PaymentIntentStatusSucceeded) }
	id := abandoned(t, piID)

	runSweep(t, newSweep(t, fake))

	status, _ := orderState(t, id)
	assert.Equal(t, "pending", status, "the order was paid for; it must not be cancelled out from under the customer")
}

// The webhook captures the order after the sweep has decided the intent is
// unpayable but before it cancels the order. The row lock re-check must leave
// the captured order alone.
func TestAbandonedOrderCleanup_CaptureRacingTheOrderCancelWins(t *testing.T) {
	fake := paymentstest.New()
	piID := "pi_capture_race_" + uuid.NewString()
	fake.Seed(piID, payments.PaymentIntentStatusRequiresPaymentMethod)
	id := abandoned(t, piID)

	// After the intent is cancelled and before the order is, the order is
	// captured and confirmed, as a webhook that won the row would leave it.
	fake.OnCancel = func(string) {
		_, err := testPool(t).Exec(context.Background(),
			`UPDATE orders SET status = 'confirmed', payment_status = 'captured' WHERE id = $1`, id)
		require.NoError(t, err)
	}

	runSweep(t, newSweep(t, fake))

	status, payment := orderState(t, id)
	assert.Equal(t, "confirmed", status)
	assert.Equal(t, "captured", payment)
}

func TestAbandonedOrderCleanup_OrderWithoutAnIntentIsCancelled(t *testing.T) {
	fake := paymentstest.New()
	id := abandoned(t, "")

	runSweep(t, newSweep(t, fake))

	status, _ := orderState(t, id)
	assert.Equal(t, "cancelled", status)
	assert.Empty(t, fake.Canceled())
}
