package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/store"
)

// abandonedOrderAge is how long a pre-paid-intent order can sit in
// pending+awaiting before the cleanup worker looks at it. Stripe does NOT
// cancel a card PaymentIntent that nobody confirms: a PaymentIntent in
// requires_payment_method stays payable until it is cancelled (Stripe's docs
// say to cancel it yourself once you no longer need it). Only some async
// methods expire on their own, and then on the method's schedule rather than
// ours. So the sweep cancels the intent itself, before it cancels the order.
const abandonedOrderAge = 24 * time.Hour

// abandonedOrderPage is how many candidates one query reads.
const abandonedOrderPage = 100

// abandonedOrderScanMax caps how many candidates a single run looks at, and so
// how many Stripe calls it makes. The sweep pages past orders it leaves alone
// (an intent still processing, a Stripe error) instead of re-reading the same
// head of the queue every hour, so a few stuck orders cannot starve the rest.
const abandonedOrderScanMax = 1000

// AbandonedOrderCleanupWorker scans for orders that were pre-created at PI
// time but never moved past pending+awaiting (customer abandoned checkout
// before confirming payment) and cancels them.
//
// An order is cancelled only once its PaymentIntent is known to be unpayable.
// Cancelling the order alone left the intent live, and a shopper with an old
// checkout tab could still pay it: money taken, order cancelled. So for each
// order with an intent the worker asks Stripe first (outside any transaction),
// and acts on what it says:
//
//   - requires_payment_method / requires_confirmation / requires_action: cancel
//     the intent at Stripe, then the order. If Stripe refuses the cancel the
//     intent is read again, because the likeliest reason is that the shopper
//     paid a moment ago.
//   - canceled: the order is cancelled; nothing to ask Stripe.
//   - processing (Klarna and other async methods) or requires_capture: left
//     alone. Money may be in flight and the webhook will finish the order.
//   - succeeded: left alone and logged at error level. The customer has paid
//     and nothing confirmed the order, which means the webhook and the confirm
//     endpoint both missed it. Finishing it is not just a status flip (a
//     subscription signup activates its subscriptions, the order confirmation
//     email goes out), and cancelling it would be wrong, so a human is told.
//   - any Stripe error: left for the next run.
//
// The order's own state is re-checked under its row lock when it is cancelled,
// since a capture may have landed in between.
//
// Cancellation still releases a coupon redemption tied to the order, but an
// abandoned order does not hold one: a coupon is claimed at capture, so a
// checkout nobody paid for never took the code out of circulation and the
// release here is a no-op. It stays because an order that was paid for and is
// cancelled later reaches the same call through CancelOrder.
type AbandonedOrderCleanupWorker struct {
	river.WorkerDefaults[AbandonedOrderCleanupArgs]
	orderSvc *app.OrderService
	pool     *pgxpool.Pool
	payments payments.Provider
}

// NewAbandonedOrderCleanupWorker creates a new AbandonedOrderCleanupWorker.
func NewAbandonedOrderCleanupWorker(orderSvc *app.OrderService, pool *pgxpool.Pool, provider payments.Provider) *AbandonedOrderCleanupWorker {
	return &AbandonedOrderCleanupWorker{orderSvc: orderSvc, pool: pool, payments: provider}
}

// abandonedOrderTimeout replaces River's one-minute default: each order costs
// one or two Stripe calls in sequence, so a full scan takes minutes.
const abandonedOrderTimeout = 15 * time.Minute

// Timeout implements river.Worker.
func (w *AbandonedOrderCleanupWorker) Timeout(*river.Job[AbandonedOrderCleanupArgs]) time.Duration {
	return abandonedOrderTimeout
}

// sweepOutcome is what the sweep did with one order.
type sweepOutcome int

const (
	sweepCancelled sweepOutcome = iota
	// sweepLeft: not cancelled, for a reason that is expected (money in flight,
	// the order moved on, Stripe not answering). Tried again next run.
	sweepLeft
	// sweepPaid: the intent has succeeded but the order was never confirmed.
	sweepPaid
)

// Work scans for abandoned orders and handles each on its own, so a single bad
// order doesn't block the rest of the batch.
func (w *AbandonedOrderCleanupWorker) Work(ctx context.Context, _ *river.Job[AbandonedOrderCleanupArgs]) error {
	logger := logging.FromContext(ctx)
	cutoff := time.Now().Add(-abandonedOrderAge)

	var (
		after                    *store.AbandonedOrderRef
		scanned, cancelled, left int
		paid                     int
	)
	for scanned < abandonedOrderScanMax {
		var page []store.AbandonedOrderRef
		err := store.Tx(ctx, w.pool, func(tx pgx.Tx) error {
			var txErr error
			page, txErr = w.orderSvc.ListAbandonedOrders(ctx, tx, cutoff, after, abandonedOrderPage)
			return txErr
		})
		if err != nil {
			return fmt.Errorf("list abandoned orders: %w", err)
		}
		if len(page) == 0 {
			break
		}
		after = &page[len(page)-1]

		for _, ref := range page {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			scanned++
			switch w.sweepOrder(ctx, ref) {
			case sweepCancelled:
				cancelled++
			case sweepPaid:
				paid++
			default:
				left++
			}
		}
		if len(page) < abandonedOrderPage {
			break
		}
	}
	if cancelled > 0 || paid > 0 {
		logger.InfoContext(ctx, "abandoned order cleanup",
			"cancelled", cancelled, "left", left, "paid_unconfirmed", paid, "scanned", scanned)
	}
	return nil
}

// sweepOrder settles one candidate. It never returns an error: whatever goes
// wrong is logged and the order is left for the next run.
func (w *AbandonedOrderCleanupWorker) sweepOrder(ctx context.Context, ref store.AbandonedOrderRef) sweepOutcome {
	logger := logging.FromContext(ctx)

	if ref.PaymentIntentID != nil {
		intentID := *ref.PaymentIntentID
		pi, err := w.payments.GetPaymentIntent(ctx, intentID)
		if err != nil {
			logger.WarnContext(ctx, "abandoned order cleanup: could not read payment intent; leaving order",
				"order_id", ref.ID, "payment_intent_id", intentID, "error", err)
			return sweepLeft
		}

		switch pi.Status {
		case payments.PaymentIntentStatusCanceled:
			// Unpayable already; go on and cancel the order.
		case payments.PaymentIntentStatusSucceeded:
			logger.ErrorContext(ctx, "abandoned order cleanup: payment succeeded but order was never confirmed; needs manual recovery",
				"order_id", ref.ID, "payment_intent_id", intentID)
			return sweepPaid
		case payments.PaymentIntentStatusProcessing, payments.PaymentIntentStatusRequiresCapture:
			// Money may be moving. The webhook finishes the order.
			return sweepLeft
		default:
			// requires_payment_method, requires_confirmation, requires_action.
			if err := w.payments.CancelPaymentIntent(ctx, intentID); err != nil {
				// The usual cause is that the shopper paid after we read it.
				// Read again: only a cancelled intent lets the order go.
				again, getErr := w.payments.GetPaymentIntent(ctx, intentID)
				switch {
				case getErr != nil:
					logger.WarnContext(ctx, "abandoned order cleanup: could not cancel payment intent; leaving order",
						"order_id", ref.ID, "payment_intent_id", intentID, "error", err)
					return sweepLeft
				case again.Status == payments.PaymentIntentStatusCanceled:
					// Cancelled by someone else in the meantime. Fine.
				case again.Status == payments.PaymentIntentStatusSucceeded:
					logger.ErrorContext(ctx, "abandoned order cleanup: payment succeeded during cleanup but order was never confirmed; needs manual recovery",
						"order_id", ref.ID, "payment_intent_id", intentID)
					return sweepPaid
				default:
					logger.WarnContext(ctx, "abandoned order cleanup: could not cancel payment intent; leaving order",
						"order_id", ref.ID, "payment_intent_id", intentID, "status", string(again.Status), "error", err)
					return sweepLeft
				}
			}
		}
	}

	var done bool
	err := store.Tx(ctx, w.pool, func(tx pgx.Tx) error {
		var txErr error
		done, txErr = w.orderSvc.CancelAbandonedOrder(ctx, tx, ref.ID, ref.PaymentIntentID, app.Actor{
			Type: domain.AuditActorTypeSystem,
			Name: "abandoned_order_cleanup",
		})
		return txErr
	})
	if err != nil {
		if errors.Is(err, app.ErrOrderNotCancellable) || errors.Is(err, app.ErrOrderNotFound) {
			return sweepLeft
		}
		logger.ErrorContext(ctx, "abandoned order cleanup: cancel failed", "order_id", ref.ID, "error", err)
		return sweepLeft
	}
	if !done {
		// A capture (or another change) won the race for the row.
		return sweepLeft
	}
	return sweepCancelled
}
