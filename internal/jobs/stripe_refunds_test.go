package jobs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v82"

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

// These tests drive the Stripe webhook worker and the admin refund against a
// real database, with the real enqueuer inserting into River's own table (no
// River workers run: the email jobs are counted, not sent). They commit, as
// every worker test here does, because the code under test opens its own
// transactions. Fixtures are fresh per test.

const chargeCents = 11300 // testutil.CreateOrder's default total

// refundWorld is one paid order and everything that can act on it.
type refundWorld struct {
	t        *testing.T
	provider *paymentstest.Provider
	orders   *app.OrderService
	webhooks *app.WebhookService
	worker   *jobs.StripeWebhookWorker
	river    *river.Client[pgx.Tx]

	order      *domain.Order
	customerID uuid.UUID
	intentID   string
}

func newRefundWorld(t *testing.T, provider *paymentstest.Provider) *refundWorld {
	t.Helper()
	ctx := context.Background()
	pool := testPool(t)
	if provider == nil {
		provider = paymentstest.New()
	}
	client := insertOnlyRiver(t)
	enq := jobs.NewEnqueuer(client)

	orderStore := store.NewOrderStore(nil)
	orders := app.NewOrderService(orderStore, audit.NewAuditWriter(), metrics.NewRegistry()).
		WithEnqueuer(enq).
		WithRefunds(provider, store.NewAuditStore())
	checkout := app.NewCheckoutService(orderStore, store.NewCustomerStore(), store.NewDiscountStore(),
		store.NewSettingsStore(), store.NewShippingStore(), provider, nil,
		audit.NewAuditWriter(), metrics.NewRegistry()).WithCheckoutConfirmDeps(store.NewCartStore(), enq)
	subs := app.NewSubscriptionService(store.NewSubscriptionStore(nil), orderStore, audit.NewAuditWriter(), metrics.NewRegistry())
	webhooks := app.NewWebhookService(store.NewWebhookStore()).WithProcessing(orders, checkout, subs, enq, provider)

	// The charge the order was paid with, made through the fake so a refund
	// of it is a real refund there.
	pi, err := provider.CreatePaymentIntent(ctx, payments.CreatePaymentIntentRequest{AmountCents: chargeCents, Currency: "usd"})
	require.NoError(t, err)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	cust := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, cust.ID)
	order := testutil.CreateOrder(t, tx, cust.ID, addr.ID, addr.ID,
		testutil.WithOrderStatus(domain.OrderStatusConfirmed),
		testutil.WithPaymentStatus(domain.PaymentStatusCaptured))
	_, err = tx.Exec(ctx, `UPDATE orders SET stripe_payment_intent_id = $2 WHERE id = $1`, order.ID, pi.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	return &refundWorld{
		t: t, provider: provider, orders: orders, webhooks: webhooks, river: client,
		worker: jobs.NewStripeWebhookWorker(webhooks, pool, metrics.NewRegistry()),
		order:  order, customerID: cust.ID, intentID: pi.ID,
	}
}

// chargeEvent is a charge.refunded payload as a current API version sends it:
// running totals and no refunds list.
func (w *refundWorld) chargeEvent(amountRefunded int) json.RawMessage {
	raw, err := json.Marshal(map[string]any{
		"id": "ch_" + w.intentID, "payment_intent": w.intentID,
		"amount": chargeCents, "amount_refunded": amountRefunded,
		"refunded": amountRefunded >= chargeCents,
	})
	require.NoError(w.t, err)
	return raw
}

// store persists an event and enqueues its job, as the webhook handler does in
// one transaction, and returns the row id. nil from PersistEvent is a duplicate.
func (w *refundWorld) store(eventID, eventType string, payload json.RawMessage) *uuid.UUID {
	w.t.Helper()
	var id *uuid.UUID
	require.NoError(w.t, store.Tx(context.Background(), testPool(w.t), func(tx pgx.Tx) error {
		ev, err := w.webhooks.PersistEvent(context.Background(), tx, "stripe", eventID, eventType, payload)
		if err != nil || ev == nil {
			return err
		}
		id = &ev.ID
		_, err = w.river.InsertTx(context.Background(), tx, jobs.StripeWebhookArgs{WebhookEventID: ev.ID}, nil)
		return err
	}))
	return id
}

func (w *refundWorld) work(id uuid.UUID) error {
	return w.worker.Work(context.Background(), &river.Job[jobs.StripeWebhookArgs]{
		JobRow: &rivertype.JobRow{ID: 1, Attempt: 1},
		Args:   jobs.StripeWebhookArgs{WebhookEventID: id},
	})
}

// deliver stores a charge.refunded event and runs its job.
func (w *refundWorld) deliver(eventID string, amountRefunded int) uuid.UUID {
	w.t.Helper()
	id := w.store(eventID, payments.EventChargeRefunded, w.chargeEvent(amountRefunded))
	require.NotNil(w.t, id)
	require.NoError(w.t, w.work(*id))
	return *id
}

func (w *refundWorld) refund(amount int64) payments.RefundResult {
	w.t.Helper()
	res, err := w.provider.Refund(context.Background(), payments.RefundRequest{PaymentIntentID: w.intentID, AmountCents: amount})
	require.NoError(w.t, err)
	return *res
}

func (w *refundWorld) reload() *domain.Order {
	w.t.Helper()
	tx, err := testPool(w.t).Begin(context.Background())
	require.NoError(w.t, err)
	defer tx.Rollback(context.Background()) //nolint:errcheck
	o, err := w.orders.GetOrderAsStaff(context.Background(), tx, w.order.ID)
	require.NoError(w.t, err)
	return o
}

type eventRow struct {
	processed bool
	failed    bool
	reason    string
}

func (w *refundWorld) eventRow(id uuid.UUID) eventRow {
	w.t.Helper()
	var processedAt, failedAt *string
	var reason *string
	require.NoError(w.t, testPool(w.t).QueryRow(context.Background(),
		`SELECT processed_at::text, failed_at::text, failure_reason FROM webhook_events WHERE id = $1`, id).
		Scan(&processedAt, &failedAt, &reason))
	r := eventRow{processed: processedAt != nil, failed: failedAt != nil}
	if reason != nil {
		r.reason = *reason
	}
	return r
}

// emails is the refund-confirmation jobs queued for the order, by refund id.
func (w *refundWorld) emails() map[string]int {
	w.t.Helper()
	rows, err := testPool(w.t).Query(context.Background(),
		`SELECT args FROM river_job WHERE kind = 'email:refund_confirmation' AND args->>'order_id' = $1`, w.order.ID.String())
	require.NoError(w.t, err)
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var raw []byte
		require.NoError(w.t, rows.Scan(&raw))
		var a jobs.RefundConfirmationArgs
		require.NoError(w.t, json.Unmarshal(raw, &a))
		_, dup := out[a.RefundID]
		require.False(w.t, dup, "two confirmation emails queued for refund %s", a.RefundID)
		out[a.RefundID] = a.RefundAmount
	}
	require.NoError(w.t, rows.Err())
	return out
}

func (w *refundWorld) auditCount(action string) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, testPool(w.t).QueryRow(context.Background(),
		`SELECT count(*) FROM audit_log WHERE resource_type = 'order' AND resource_id = $1 AND action = $2`,
		w.order.ID, action).Scan(&n))
	return n
}

// --- Bug 1: a failed event is not lost ---

func TestStripeWebhookWorker_TransientFailureThenRetry(t *testing.T) {
	w := newRefundWorld(t, nil)
	w.refund(chargeCents)
	// Stripe is down when the first attempt looks the refund up.
	w.provider.ListRefundsErr = fmt.Errorf("stripe is down")
	id := w.store("evt_"+uuid.NewString(), payments.EventChargeRefunded, w.chargeEvent(chargeCents))
	require.NotNil(t, id)

	require.Error(t, w.work(*id), "the failure goes back to River, which retries")
	row := w.eventRow(*id)
	assert.False(t, row.processed)
	assert.True(t, row.failed, "the failure is on the row")
	assert.Contains(t, row.reason, "stripe is down")
	assert.Equal(t, domain.OrderStatusConfirmed, w.reload().Status, "a failed attempt changes nothing")

	w.provider.ListRefundsErr = nil
	require.NoError(t, w.work(*id), "River's retry")
	row = w.eventRow(*id)
	assert.True(t, row.processed)
	assert.False(t, row.failed, "a retry that succeeds clears the failure")
	assert.Equal(t, domain.OrderStatusRefunded, w.reload().Status)
	assert.Len(t, w.emails(), 1)
}

func TestStripeWebhookWorker_FailureInsideTheTransactionRollsEverythingBack(t *testing.T) {
	// The effects and the processed mark are one transaction: an attempt that
	// fails after writing part of its effects leaves none of them behind.
	provider := paymentstest.New()
	w := newRefundWorld(t, provider)
	w.refund(chargeCents)
	// The email enqueue is the last write; make it the one that fails by
	// pointing the order service at an enqueuer that refuses it.
	failing := app.NewOrderService(store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry()).
		WithEnqueuer(failingRefundMail{jobs.NewEnqueuer(w.river)})
	checkout := app.NewCheckoutService(store.NewOrderStore(nil), store.NewCustomerStore(), store.NewDiscountStore(),
		store.NewSettingsStore(), store.NewShippingStore(), provider, nil, audit.NewAuditWriter(), metrics.NewRegistry())
	svc := app.NewWebhookService(store.NewWebhookStore()).WithProcessing(failing, checkout, nil, jobs.NewEnqueuer(w.river), provider)
	w.webhooks = svc
	w.worker = jobs.NewStripeWebhookWorker(svc, testPool(t), metrics.NewRegistry())

	id := w.store("evt_"+uuid.NewString(), payments.EventChargeRefunded, w.chargeEvent(chargeCents))
	require.Error(t, w.work(*id))
	got := w.reload()
	assert.Equal(t, domain.OrderStatusConfirmed, got.Status, "the status write rolled back with the failed enqueue")
	assert.Equal(t, domain.PaymentStatusCaptured, got.PaymentStatus)
	assert.False(t, w.eventRow(*id).processed)
}

type failingRefundMail struct{ app.JobEnqueuer }

func (failingRefundMail) EnqueueRefundConfirmation(context.Context, pgx.Tx, uuid.UUID, uuid.UUID, string, int) error {
	return fmt.Errorf("enqueue refused")
}

func TestStripeWebhookWorker_DuplicateDeliveryAndRerunDoNothingTwice(t *testing.T) {
	w := newRefundWorld(t, nil)
	w.refund(chargeCents)
	eventID := "evt_" + uuid.NewString()
	id := w.store(eventID, payments.EventChargeRefunded, w.chargeEvent(chargeCents))
	require.NotNil(t, id)
	require.NoError(t, w.work(*id))

	// Stripe resends the same event: the row is there, so there is no new job.
	assert.Nil(t, w.store(eventID, payments.EventChargeRefunded, w.chargeEvent(chargeCents)), "a resend is a duplicate")
	// And the same job running again (River at-least-once) is a no-op.
	require.NoError(t, w.work(*id))

	assert.Len(t, w.emails(), 1)
	assert.Equal(t, 2, w.auditCount(audit.AuditOrderStatusChanged), "one payment-status write and one order-status write, not repeated")
	assert.Equal(t, 1, w.provider.ListRefundCalls(), "the second run never reached Stripe")
}

func TestStripeWebhookWorker_EventStoredButNeverProcessedIsPickedUpLater(t *testing.T) {
	// The crash between "stored" and "processed": nothing ran, the row and its
	// job are there, and whenever the job does run the order catches up.
	ctx := context.Background()
	w := newRefundWorld(t, nil)
	tx, err := testPool(t).Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE orders SET status = 'pending', payment_status = 'awaiting' WHERE id = $1`, w.order.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	id := w.store("evt_"+uuid.NewString(), payments.EventPaymentIntentSucceeded, json.RawMessage(`{"id":"`+w.intentID+`"}`))
	require.NotNil(t, id)
	assert.False(t, w.eventRow(*id).processed)
	assert.Equal(t, domain.PaymentStatusAwaiting, w.reload().PaymentStatus, "nothing has run")

	var jobCount int
	require.NoError(t, testPool(t).QueryRow(ctx,
		`SELECT count(*) FROM river_job WHERE kind = 'stripe_webhook_event' AND args->>'webhook_event_id' = $1`, id.String()).Scan(&jobCount))
	assert.Equal(t, 1, jobCount, "the event has its job from the moment it is stored")

	require.NoError(t, w.work(*id))
	got := w.reload()
	assert.Equal(t, domain.PaymentStatusCaptured, got.PaymentStatus)
	assert.Equal(t, domain.OrderStatusConfirmed, got.Status)
	assert.True(t, w.eventRow(*id).processed)
}

func TestStripeWebhookWorker_LateFailureEventDoesNotUndoAPayment(t *testing.T) {
	// A card is declined, the customer retries and pays, and the decline's
	// event is only processed afterwards (Stripe does not promise order, and
	// the job may have been waiting for a retry). The payment stands.
	for _, status := range []domain.PaymentStatus{domain.PaymentStatusCaptured, domain.PaymentStatusRefunded} {
		t.Run(string(status), func(t *testing.T) {
			w := newRefundWorld(t, nil)
			_, err := testPool(t).Exec(context.Background(),
				`UPDATE orders SET payment_status = $2 WHERE id = $1`, w.order.ID, string(status))
			require.NoError(t, err)

			id := w.store("evt_"+uuid.NewString(), payments.EventPaymentIntentPaymentFailed, json.RawMessage(`{"id":"`+w.intentID+`"}`))
			require.NoError(t, w.work(*id))

			assert.Equal(t, status, w.reload().PaymentStatus)
			assert.True(t, w.eventRow(*id).processed)
		})
	}
}

func TestStripeWebhookWorker_UnreadablePayloadIsCancelledNotRetried(t *testing.T) {
	w := newRefundWorld(t, nil)
	id := w.store("evt_"+uuid.NewString(), payments.EventPaymentIntentSucceeded, json.RawMessage(`{}`))
	err := w.work(*id)
	var cancel *river.JobCancelError
	require.ErrorAs(t, err, &cancel)
	assert.True(t, w.eventRow(*id).failed)
}

// --- Bug 2: partial refunds are not full ---

func TestChargeRefunded_PartialRefundKeepsTheOrderFulfillable(t *testing.T) {
	ctx := context.Background()
	w := newRefundWorld(t, nil)
	re := w.refund(500)
	w.deliver("evt_"+uuid.NewString(), 500)

	got := w.reload()
	assert.Equal(t, domain.OrderStatusConfirmed, got.Status)
	assert.Equal(t, domain.PaymentStatusCaptured, got.PaymentStatus)
	assert.Equal(t, domain.FulfillmentStatusUnfulfilled, got.FulfillmentStatus)

	// It still ships (the remainder stays refundable until it does; see
	// TestIssueRefund_RemainderAfterAPartialIsOneRefundOfWhatIsLeft).
	require.NoError(t, store.Tx(ctx, testPool(t), func(tx pgx.Tx) error {
		_, err := w.orders.FulfillOrder(ctx, tx, w.order.ID, app.RefuseUnpaid, testutil.TestActor())
		return err
	}))

	// The audit record carries the amounts, and the customer is told $5.00.
	var meta map[string]any
	require.NoError(t, testPool(t).QueryRow(ctx,
		`SELECT metadata FROM audit_log WHERE resource_id = $1 AND action = $2`, w.order.ID, audit.AuditOrderPartiallyRefunded).Scan(&meta))
	assert.EqualValues(t, 500, meta["refund_amount"])
	assert.EqualValues(t, 500, meta["total_refunded"])
	assert.EqualValues(t, chargeCents, meta["charge_amount"])
	assert.EqualValues(t, chargeCents-500, meta["remaining_refundable"])
	assert.Equal(t, re.ID, meta["refund_id"])
	assert.Equal(t, map[string]int{re.ID: 500}, w.emails())
}

func TestChargeRefunded_TwoPartialsThenTheRest(t *testing.T) {
	w := newRefundWorld(t, nil)
	first := w.refund(2000)
	w.deliver("evt_"+uuid.NewString(), 2000)
	second := w.refund(1500)
	w.deliver("evt_"+uuid.NewString(), 3500)

	got := w.reload()
	assert.Equal(t, domain.OrderStatusConfirmed, got.Status, "two partials are still not a full refund")
	assert.Equal(t, domain.PaymentStatusCaptured, got.PaymentStatus)
	// The second partial is told $15.00, not the $20.00 the oldest refund was
	// and not the $35.00 running total.
	assert.Equal(t, map[string]int{first.ID: 2000, second.ID: 1500}, w.emails())

	third := w.refund(0) // the remainder
	require.EqualValues(t, chargeCents-3500, third.AmountCents)
	w.deliver("evt_"+uuid.NewString(), chargeCents)

	got = w.reload()
	assert.Equal(t, domain.OrderStatusRefunded, got.Status)
	assert.Equal(t, domain.PaymentStatusRefunded, got.PaymentStatus)
	assert.Equal(t, map[string]int{first.ID: 2000, second.ID: 1500, third.ID: chargeCents - 3500}, w.emails())
}

func TestChargeRefunded_EventsDeliveredOutOfOrderStillNameTheirOwnRefund(t *testing.T) {
	w := newRefundWorld(t, nil)
	first := w.refund(2000)
	second := w.refund(1500)
	// Stripe makes no ordering promise: the later event arrives first.
	w.deliver("evt_"+uuid.NewString(), 3500)
	w.deliver("evt_"+uuid.NewString(), 2000)
	assert.Equal(t, map[string]int{first.ID: 2000, second.ID: 1500}, w.emails())
}

// --- Bug 3: the admin refund ---

func TestIssueRefund_NonRefundableOrderNeverReachesStripe(t *testing.T) {
	ctx := context.Background()
	for name, set := range map[string]string{
		"awaiting payment": `status = 'pending', payment_status = 'awaiting'`,
		"already refunded": `status = 'refunded', payment_status = 'refunded'`,
		"cancelled":        `status = 'cancelled', payment_status = 'captured'`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newRefundWorld(t, nil)
			_, err := testPool(t).Exec(ctx, `UPDATE orders SET `+set+` WHERE id = $1`, w.order.ID)
			require.NoError(t, err)

			err = w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor())
			assert.ErrorIs(t, err, app.ErrOrderNotRefundable)
			assert.Empty(t, w.provider.Refunds(), "Stripe was never asked")
			assert.Empty(t, w.emails())
		})
	}
}

func TestIssueRefund_AdminFirstThenWebhook_OneEmail(t *testing.T) {
	ctx := context.Background()
	w := newRefundWorld(t, nil)
	require.NoError(t, w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor()))

	got := w.reload()
	assert.Equal(t, domain.OrderStatusRefunded, got.Status)
	assert.Equal(t, domain.PaymentStatusRefunded, got.PaymentStatus)
	require.Len(t, w.emails(), 1, "the admin path sends the mail")
	assert.Equal(t, 1, w.auditCount(audit.AuditOrderRefunded))

	// The webhook for the same refund lands afterwards, and again on redelivery.
	eventID := "evt_" + uuid.NewString()
	id := w.store(eventID, payments.EventChargeRefunded, w.chargeEvent(chargeCents))
	require.NoError(t, w.work(*id))
	assert.Nil(t, w.store(eventID, payments.EventChargeRefunded, w.chargeEvent(chargeCents)))
	require.NoError(t, w.work(*id))

	assert.Equal(t, map[string]int{w.provider.RefundIDs()[0]: chargeCents}, w.emails(), "still exactly one, with the full amount")
}

func TestIssueRefund_WebhookFirstThenAdmin_OneEmailAndSuccess(t *testing.T) {
	ctx := context.Background()
	provider := paymentstest.New()
	w := newRefundWorld(t, provider)
	// The webhook is processed between Stripe's answer and the admin's write:
	// the race the old code lost.
	raced := &racingProvider{Provider: provider}
	raced.afterRefund = func() {
		id := w.store("evt_"+uuid.NewString(), payments.EventChargeRefunded, w.chargeEvent(chargeCents))
		require.NoError(t, w.work(*id))
	}
	w.orders.WithRefunds(raced, store.NewAuditStore())

	require.NoError(t, w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor()),
		"the refund worked, so staff are not shown an error")
	assert.Equal(t, domain.OrderStatusRefunded, w.reload().Status)
	assert.Equal(t, map[string]int{provider.RefundIDs()[0]: chargeCents}, w.emails())
	assert.Equal(t, 1, w.provider.RefundCount())
}

type racingProvider struct {
	*paymentstest.Provider
	afterRefund func()
}

func (r *racingProvider) Refund(ctx context.Context, req payments.RefundRequest) (*payments.RefundResult, error) {
	res, err := r.Provider.Refund(ctx, req)
	if err == nil && r.afterRefund != nil {
		r.afterRefund()
	}
	return res, err
}

func TestIssueRefund_RemainderAfterAPartialIsOneRefundOfWhatIsLeft(t *testing.T) {
	ctx := context.Background()
	w := newRefundWorld(t, nil)
	partial := w.refund(500)
	w.deliver("evt_"+uuid.NewString(), 500)

	require.NoError(t, w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor()))
	assert.Equal(t, domain.OrderStatusRefunded, w.reload().Status)

	ids := w.provider.RefundIDs()
	require.Len(t, ids, 2)
	assert.Equal(t, map[string]int{partial.ID: 500, ids[1]: chargeCents - 500}, w.emails())
}

func TestIssueRefund_IdempotencyKeyTreatsALostAnswerAndARealFailureDifferently(t *testing.T) {
	ctx := context.Background()

	t.Run("a lost answer is retried under the same key and refunds once", func(t *testing.T) {
		provider := paymentstest.New()
		provider.LoseRefundResponses = true
		w := newRefundWorld(t, provider)

		err := w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor())
		require.ErrorIs(t, err, paymentstest.ErrTimeout)
		assert.Equal(t, domain.OrderStatusConfirmed, w.reload().Status)
		assert.Equal(t, 0, w.auditCount(audit.AuditOrderRefundFailed), "a timeout is not an answer")

		provider.LoseRefundResponses = false
		require.NoError(t, w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor()))
		assert.Equal(t, 1, w.provider.RefundCount(), "Stripe made one refund")
		assert.EqualValues(t, chargeCents, provider.RefundedCents(w.intentID))
		assert.Equal(t, domain.OrderStatusRefunded, w.reload().Status)
		assert.Len(t, w.emails(), 1)
	})

	t.Run("a real failure is retried under a fresh key", func(t *testing.T) {
		provider := paymentstest.New()
		w := newRefundWorld(t, provider)
		provider.RefundErr = &stripe.Error{HTTPStatusCode: 500, Msg: "api_error"}

		err := w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor())
		require.Error(t, err)
		assert.Equal(t, 1, w.auditCount(audit.AuditOrderRefundFailed))
		assert.Equal(t, domain.OrderStatusConfirmed, w.reload().Status)

		provider.RefundErr = nil
		require.NoError(t, w.orders.IssueRefund(ctx, testPool(t), w.order.ID, testutil.TestActor()))
		reqs := provider.Refunds()
		require.Len(t, reqs, 1)
		assert.Equal(t, fmt.Sprintf("hiri-order-refund-%s-1", w.order.ID), reqs[0].IdempotencyKey,
			"the key moved on, because Stripe stores a failure under the old one")
		assert.Equal(t, domain.OrderStatusRefunded, w.reload().Status)
	})
}

// --- River uniqueness, checked rather than assumed ---

func TestRefundConfirmationUniqueness(t *testing.T) {
	ctx := context.Background()
	client := insertOnlyRiver(t)
	enq := jobs.NewEnqueuer(client)
	orderID, customerID := uuid.New(), uuid.New()
	refundID := "re_" + uuid.NewString()

	count := func() int {
		var n int
		require.NoError(t, testPool(t).QueryRow(ctx,
			`SELECT count(*) FROM river_job WHERE kind = 'email:refund_confirmation' AND args->>'refund_id' = $1`, refundID).Scan(&n))
		return n
	}
	enqueue := func(amount int) {
		require.NoError(t, store.Tx(ctx, testPool(t), func(tx pgx.Tx) error {
			return enq.EnqueueRefundConfirmation(ctx, tx, orderID, customerID, refundID, amount)
		}))
	}
	setState := func(state string) {
		_, err := testPool(t).Exec(ctx,
			`UPDATE river_job SET state = $2, finalized_at = now() WHERE kind = 'email:refund_confirmation' AND args->>'refund_id' = $1`, refundID, state)
		require.NoError(t, err)
	}

	enqueue(500)
	enqueue(500)
	assert.Equal(t, 1, count(), "queued twice, one job")

	enqueue(9999)
	assert.Equal(t, 1, count(), "the key is the refund, not the amount a path happened to compute")

	setState("completed")
	enqueue(500)
	assert.Equal(t, 1, count(), "a completed job still blocks while River retains it")

	setState("discarded")
	enqueue(500)
	assert.Equal(t, 2, count(), "a discarded mail was never sent, so asking again is allowed")
}
