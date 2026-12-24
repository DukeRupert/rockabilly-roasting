package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/store"
)

// WebhookService persists inbound webhook events and processes the Stripe ones.
//
// The webhook_events table is itself the audit record for webhooks — no separate
// audit_log entries are recorded for receiving one.
//
// Receiving and processing are separate on purpose. The HTTP handler verifies
// the signature, then stores the event and enqueues its River job in one
// transaction (PersistEvent), and answers 200. If that fails it answers 500 and
// Stripe resends. Processing (ProcessStripeEvent) runs in the job, which River
// retries, so a failure or a crash between "stored" and "done" is picked up
// again instead of being lost behind a 200.
type WebhookService struct {
	events *store.WebhookStore

	// Wired by WithProcessing; without them only PersistEvent works.
	orders        *OrderService
	checkout      *CheckoutService
	subscriptions *SubscriptionService
	enqueuer      JobEnqueuer
	provider      payments.Provider
}

// NewWebhookService creates a new WebhookService.
func NewWebhookService(events *store.WebhookStore) *WebhookService {
	return &WebhookService{events: events}
}

// WithProcessing wires what processing an event needs. Wiring-time only. The
// enqueuer routes the emails through the same quiet-hours-aware path the
// renewal batch uses.
func (s *WebhookService) WithProcessing(orders *OrderService, checkout *CheckoutService, subscriptions *SubscriptionService, enqueuer JobEnqueuer, provider payments.Provider) *WebhookService {
	s.orders = orders
	s.checkout = checkout
	s.subscriptions = subscriptions
	s.enqueuer = enqueuer
	s.provider = provider
	return s
}

// PersistEvent inserts a new webhook event. If the provider+eventID pair already
// exists, it returns (nil, nil) — callers must treat a nil event as "duplicate,
// already stored (and so already queued), nothing to do".
func (s *WebhookService) PersistEvent(ctx context.Context, tx pgx.Tx, provider, eventID, eventType string, payload json.RawMessage) (*domain.WebhookEvent, error) {
	event, err := s.events.Create(ctx, tx, provider, eventID, eventType, payload)
	if err != nil {
		return nil, fmt.Errorf("persist webhook event: %w", err)
	}
	return event, nil
}

// MarkProcessed marks a webhook event as successfully processed.
func (s *WebhookService) MarkProcessed(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := s.events.MarkProcessed(ctx, tx, id); err != nil {
		return fmt.Errorf("mark webhook processed: %w", err)
	}
	return nil
}

// MarkFailed records why the latest attempt at an event failed. The row stays
// unprocessed; a later attempt that succeeds clears the note.
func (s *WebhookService) MarkFailed(ctx context.Context, tx pgx.Tx, id uuid.UUID, reason string) error {
	if err := s.events.MarkFailed(ctx, tx, id, &reason); err != nil {
		return fmt.Errorf("mark webhook failed: %w", err)
	}
	return nil
}

// HandlesStripeEvent reports whether an event type does anything when processed.
// An event of any other type needs no job: the handler stores it already marked
// processed.
func HandlesStripeEvent(eventType string) bool {
	switch eventType {
	case payments.EventPaymentIntentSucceeded,
		payments.EventPaymentIntentPaymentFailed,
		payments.EventPaymentIntentCanceled,
		payments.EventChargeRefunded:
		return true
	}
	return false
}

// ErrWebhookPayloadInvalid is a stored webhook event whose payload cannot be
// read. Retrying cannot change that, so its job is cancelled, not retried. It
// is not in errors.go because it never reaches a visitor: only the job sees it.
var ErrWebhookPayloadInvalid = errors.New("webhook payload invalid")

// WebhookOutcome is how one processing attempt ended, as the metrics label it.
type WebhookOutcome string

const (
	// WebhookSucceeded: this attempt processed the event.
	WebhookSucceeded WebhookOutcome = "success"
	// WebhookAlreadyProcessed: an earlier attempt had; this one did nothing.
	WebhookAlreadyProcessed WebhookOutcome = "duplicate"
	// WebhookFailed: the attempt failed and the event is still unprocessed.
	WebhookFailed WebhookOutcome = "failed"
)

// maxFailureReason keeps a runaway error out of the row.
const maxFailureReason = 2000

// ProcessStripeEvent processes the stored event with the given row id.
//
// Safe to run more than once, and concurrently: the event row is locked while
// it is processed, an event already marked processed is a no-op, and the
// effects and the processed mark are one transaction, so they happen together
// or not at all. A failure rolls the effects back, is noted on the row in a
// transaction of its own, and is returned so River retries.
//
// Anything that must reach Stripe is done first, outside any transaction.
func (s *WebhookService) ProcessStripeEvent(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) (eventType string, outcome WebhookOutcome, err error) {
	var event *domain.WebhookEvent
	if err = store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var getErr error
		event, getErr = s.events.GetByIDForUpdate(ctx, tx, id)
		return getErr
	}); err != nil {
		return "", WebhookFailed, err
	}
	if event.ProcessedAt != nil {
		return event.EventType, WebhookAlreadyProcessed, nil
	}

	// Phase 2: what only Stripe can tell us, with no transaction open.
	var refund *chargeRefund
	if event.EventType == payments.EventChargeRefunded {
		if refund, err = s.resolveChargeRefund(ctx, event.Payload); err != nil {
			s.noteFailure(ctx, pool, id, err)
			return event.EventType, WebhookFailed, err
		}
	}

	// Phase 3: the effects and the processed mark, together.
	outcome = WebhookSucceeded
	err = store.Tx(ctx, pool, func(tx pgx.Tx) error {
		locked, err := s.events.GetByIDForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if locked.ProcessedAt != nil {
			outcome = WebhookAlreadyProcessed
			return nil
		}
		if err := s.dispatch(ctx, tx, locked, refund); err != nil {
			return err
		}
		return s.events.MarkProcessed(ctx, tx, id)
	})
	if err != nil {
		s.noteFailure(ctx, pool, id, err)
		return event.EventType, WebhookFailed, err
	}
	return event.EventType, outcome, nil
}

// noteFailure writes why an attempt failed. The failed attempt's transaction
// has rolled back, so this is a transaction of its own; if it fails too the
// error being returned still reaches River, which is the record that matters.
func (s *WebhookService) noteFailure(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, cause error) {
	reason := cause.Error()
	if len(reason) > maxFailureReason {
		reason = reason[:maxFailureReason]
	}
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return s.MarkFailed(ctx, tx, id, reason)
	}); err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "webhook: record failure", "webhook_event_id", id, "error", err)
	}
}

func (s *WebhookService) dispatch(ctx context.Context, tx pgx.Tx, event *domain.WebhookEvent, refund *chargeRefund) error {
	switch event.EventType {
	case payments.EventPaymentIntentSucceeded:
		return s.paymentIntentSucceeded(ctx, tx, event.Payload)
	case payments.EventPaymentIntentPaymentFailed:
		return s.paymentIntentFailed(ctx, tx, event.Payload)
	case payments.EventPaymentIntentCanceled:
		return s.paymentIntentCanceled(ctx, tx, event.Payload)
	case payments.EventChargeRefunded:
		return s.chargeRefunded(ctx, tx, refund)
	default:
		// Unhandled event type — not an error, nothing to do.
		return nil
	}
}

func webhookActor() Actor {
	return Actor{Type: domain.AuditActorTypeSystem, Name: "stripe_webhook"}
}

// paymentIntentSucceeded drives the pre-created order to confirmed when
// Stripe reports the PI as succeeded. Idempotent — if the order has already
// been transitioned (e.g. by the redirect-back path) this no-ops cleanly via
// ConfirmCheckoutPayment's row-level lock.
//
// For subscription-signup orders (pre-created by the subscribe flow), payment
// success is also what brings the subscription itself into existence — this
// webhook is the safety net that activates it even when the customer's
// browser never came back to call /api/subscribe/confirm.
func (s *WebhookService) paymentIntentSucceeded(ctx context.Context, tx pgx.Tx, payload []byte) error {
	piID, err := extractPaymentIntentID(payload)
	if err != nil {
		return err
	}
	logger := logging.FromContext(ctx)

	order, transitioned, err := s.checkout.ConfirmCheckoutPayment(ctx, tx, piID, webhookActor())
	if err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			logger.WarnContext(ctx, "webhook: no order for PI", "payment_intent_id", piID)
			return nil // PI might not be associated with an order yet
		}
		return fmt.Errorf("confirm checkout payment: %w", err)
	}

	if !transitioned {
		// Money was captured but the order can't move forward — almost
		// always a benign idempotent re-entry, but a cancelled order
		// here means a real capture with nothing to fulfil. Shout.
		if order.Status == domain.OrderStatusCancelled {
			logger.ErrorContext(ctx, "webhook: payment succeeded for cancelled order — needs manual refund or restore",
				"order_id", order.ID, "order_number", order.Number, "payment_intent_id", piID)
		}
		return nil
	}

	if IsSubscriptionSignupOrder(order.Metadata) {
		subs, err := s.subscriptions.ActivateFromSignupOrder(ctx, tx, order, webhookActor())
		if err != nil {
			return fmt.Errorf("activate signup subscription: %w", err)
		}
		if len(subs) > 0 {
			ids := make([]uuid.UUID, len(subs))
			for i, sub := range subs {
				ids[i] = sub.ID
			}
			if err := s.enqueuer.EnqueueSubscriptionConfirm(ctx, tx, ids, subs[0].CustomerID); err != nil {
				return fmt.Errorf("enqueue subscription confirm email: %w", err)
			}
		}
	}
	return nil
}

// paymentIntentFailed marks the order's payment as failed.
func (s *WebhookService) paymentIntentFailed(ctx context.Context, tx pgx.Tx, payload []byte) error {
	piID, err := extractPaymentIntentID(payload)
	if err != nil {
		return err
	}
	logger := logging.FromContext(ctx)

	order, err := s.orders.GetOrderByStripePaymentIntentIDForUpdate(ctx, tx, piID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			logger.WarnContext(ctx, "webhook: no order for failed PI", "payment_intent_id", piID)
			return nil
		}
		return fmt.Errorf("get order by PI: %w", err)
	}

	// Only an order still waiting for its money can fail. Already failed is a
	// repeat. Anything further along means a later attempt on the same
	// PaymentIntent went through and this event is late (Stripe does not
	// promise order, and this job may have been retried), so the payment stands
	// and no past-due notice goes out.
	if order.PaymentStatus != domain.PaymentStatusAwaiting && order.PaymentStatus != domain.PaymentStatusAuthorized {
		return nil
	}

	if _, err := s.orders.UpdatePaymentStatus(ctx, tx, order.ID, domain.PaymentStatusFailed, webhookActor()); err != nil {
		return fmt.Errorf("update payment status failed: %w", err)
	}

	// Pre-created orders (retail checkout and subscribe signups) stay in
	// pending+failed rather than being cancelled here: the PaymentIntent
	// is still live and the customer may fix their card and retry it —
	// ConfirmCheckoutPayment accepts the failed → captured transition.
	// If they never do, the abandoned-order sweep cancels the order after
	// its grace window. Nothing has to be done about the coupon either
	// way: it is claimed at capture, so a failed payment never held it.

	// If this order belongs to a subscription, mark it past_due and notify
	// the customer — but only on the active → past_due transition.
	// MarkPastDue returns ErrSubscriptionNotActive if the subscription is
	// already past_due (or in another non-active state), in which case the
	// customer was already notified by the original transition.
	if order.SubscriptionID != nil && order.CustomerID != nil {
		if _, err := s.subscriptions.MarkPastDue(ctx, tx, *order.SubscriptionID); err != nil {
			if errors.Is(err, ErrSubscriptionNotActive) {
				return nil
			}
			return fmt.Errorf("mark subscription past_due: %w", err)
		}
		// Route through the enqueuer (not a raw InsertTx) so this past-due
		// notice respects notification quiet hours like the renewal-batch
		// path does — a 2am card-decline webhook shouldn't ping the customer.
		// This webhook fires on the active → past_due transition, so it is
		// always the customer's first word that a charge failed.
		if err := s.enqueuer.EnqueuePastDueNotice(ctx, tx, []uuid.UUID{*order.SubscriptionID}, *order.CustomerID, dunningEmailFirst); err != nil {
			return fmt.Errorf("enqueue past-due email: %w", err)
		}
	}
	return nil
}

// paymentIntentCanceled cancels the linked order. Stripe auto-cancels
// PaymentIntents that the customer never finished authorizing (Klarna 48h
// timeout, abandoned card flows that the merchant manually cancels, etc.).
// CancelOrder releases any coupon redemption. Idempotent.
func (s *WebhookService) paymentIntentCanceled(ctx context.Context, tx pgx.Tx, payload []byte) error {
	piID, err := extractPaymentIntentID(payload)
	if err != nil {
		return err
	}
	logger := logging.FromContext(ctx)

	order, err := s.orders.GetOrderByStripePaymentIntentIDForUpdate(ctx, tx, piID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			logger.WarnContext(ctx, "webhook: no order for canceled PI", "payment_intent_id", piID)
			return nil
		}
		return fmt.Errorf("get order by PI: %w", err)
	}

	// Only cancel pre-payment intent orders. If the order has already
	// been confirmed (e.g. payment was eventually captured before the
	// PI was canceled — unusual but possible), leave it alone.
	if order.Status != domain.OrderStatusPending {
		return nil
	}

	if _, err := s.orders.CancelOrder(ctx, tx, order.ID, webhookActor()); err != nil {
		if errors.Is(err, ErrOrderNotCancellable) {
			return nil
		}
		return fmt.Errorf("cancel order on PI canceled: %w", err)
	}
	return nil
}

// chargeRefund is a charge.refunded event with the refund it fired for worked
// out, ready to apply inside a transaction.
type chargeRefund struct {
	intentID string
	StripeRefund
}

// chargeRefunded applies a refund Stripe reports; see OrderService.ApplyStripeRefund.
func (s *WebhookService) chargeRefunded(ctx context.Context, tx pgx.Tx, r *chargeRefund) error {
	err := s.orders.ApplyStripeRefund(ctx, tx, r.intentID, r.StripeRefund, webhookActor())
	if errors.Is(err, ErrOrderNotFound) {
		logging.FromContext(ctx).WarnContext(ctx, "webhook: no order for refunded charge", "payment_intent_id", r.intentID)
		return nil
	}
	return err
}

// --- Helpers ---

// extractPaymentIntentID pulls the PaymentIntent ID from a payment_intent event's data.
func extractPaymentIntentID(data []byte) (string, error) {
	var obj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return "", fmt.Errorf("unmarshal PI event: %w: %w", err, ErrWebhookPayloadInvalid)
	}
	if obj.ID == "" {
		return "", fmt.Errorf("missing payment_intent ID in event data: %w", ErrWebhookPayloadInvalid)
	}
	return obj.ID, nil
}

// resolveChargeRefund reads a charge.refunded event and works out which refund
// it fired for and for how much.
//
// What Stripe documents, and what this relies on:
//   - The event's charge carries the running totals (amount, amount_refunded,
//     refunded), so whether the charge is now fully refunded is always known.
//   - It does not reliably carry the refund itself. Since API version
//     2022-11-15 a Charge no longer includes its refunds list unless expanded,
//     and webhook events are never expanded, so an endpoint on a current API
//     version gets none. One on an older version may get it.
//   - Where a list is returned it is newest first, as every Stripe list is.
//     The code this replaced took the last entry as the newest, which is the
//     oldest: right for a charge refunded once, wrong for the second partial.
//
// So the refund is found by running totals: sort the charge's refunds oldest
// first and take the one after which the cumulative sum equals this event's
// amount_refunded. That is exactly the refund that moved the total to the
// value this event reports, whatever order events are delivered in, and it
// gives the refund id the admin path also knows. The refunds come from the
// event when it has them and from Stripe when it does not (outside any
// transaction; a failure here is returned so the job retries).
func (s *WebhookService) resolveChargeRefund(ctx context.Context, payload []byte) (*chargeRefund, error) {
	var obj struct {
		ID             string `json:"id"`
		PaymentIntent  string `json:"payment_intent"`
		Amount         int    `json:"amount"`
		AmountRefunded int    `json:"amount_refunded"`
		Refunded       bool   `json:"refunded"`
		Refunds        struct {
			Data []struct {
				ID      string `json:"id"`
				Amount  int64  `json:"amount"`
				Status  string `json:"status"`
				Created int64  `json:"created"`
			} `json:"data"`
		} `json:"refunds"`
	}
	if err := json.Unmarshal(payload, &obj); err != nil {
		return nil, fmt.Errorf("unmarshal charge event: %w: %w", err, ErrWebhookPayloadInvalid)
	}
	if obj.PaymentIntent == "" {
		return nil, fmt.Errorf("missing payment_intent in charge event data: %w", ErrWebhookPayloadInvalid)
	}

	var records []payments.RefundRecord
	for _, r := range obj.Refunds.Data {
		records = append(records, payments.RefundRecord{
			ID: r.ID, Status: payments.RefundStatus(r.Status), AmountCents: r.Amount, Created: time.Unix(r.Created, 0).UTC(),
		})
	}
	if len(records) == 0 {
		var err error
		if records, err = s.provider.ListRefunds(ctx, obj.PaymentIntent); err != nil {
			return nil, fmt.Errorf("look up refunds for %s: %w", obj.PaymentIntent, err)
		}
	}

	refundID, amount := pickRefund(obj.AmountRefunded, records)
	if refundID == "" {
		// The totals did not line up with any refund Stripe lists. Name the
		// refund by the running total instead, so a redelivery or a second
		// path at least agrees with itself.
		refundID = fmt.Sprintf("charge:%s:total:%d", obj.ID, obj.AmountRefunded)
	}

	return &chargeRefund{
		intentID: obj.PaymentIntent,
		StripeRefund: StripeRefund{
			RefundID:           refundID,
			AmountCents:        amount,
			TotalRefundedCents: obj.AmountRefunded,
			ChargeAmountCents:  obj.Amount,
			Full:               obj.Refunded || (obj.Amount > 0 && obj.AmountRefunded >= obj.Amount),
		},
	}, nil
}

// pickRefund finds the refund after which the charge's refunded total was
// total. records may be in any order; failed and canceled refunds never moved
// money and are ignored. When no refund lands exactly on total it returns an
// empty id and the part of total that no earlier refund accounts for.
func pickRefund(total int, records []payments.RefundRecord) (string, int) {
	live := make([]payments.RefundRecord, 0, len(records))
	for _, r := range records {
		if r.Status == payments.RefundStatusFailed || r.Status == payments.RefundStatusCanceled {
			continue
		}
		live = append(live, r)
	}
	// Stripe lists newest first, so reverse before a stable sort by time: refunds
	// made in the same second keep oldest-first order.
	for i, j := 0, len(live)-1; i < j; i, j = i+1, j-1 {
		live[i], live[j] = live[j], live[i]
	}
	sort.SliceStable(live, func(i, j int) bool { return live[i].Created.Before(live[j].Created) })

	cum := 0
	for _, r := range live {
		cum += int(r.AmountCents)
		if cum == total {
			return r.ID, int(r.AmountCents)
		}
	}
	// No exact landing. Charge what no prior refund accounts for.
	prior := 0
	for _, r := range live {
		if prior+int(r.AmountCents) > total {
			break
		}
		prior += int(r.AmountCents)
	}
	return "", total - prior
}
