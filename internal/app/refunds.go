package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/store"
)

// refunds is what OrderService.IssueRefund needs beyond the order store: the
// payments provider to refund through, and the audit log to read past failures
// from. Both are wired by WithRefunds.
type refunds struct {
	provider payments.Provider
	audit    *store.AuditStore
}

// WithRefunds wires staff refunds through Stripe (IssueRefund). Wiring-time only.
func (s *OrderService) WithRefunds(provider payments.Provider, auditEntries *store.AuditStore) *OrderService {
	s.refunds = refunds{provider: provider, audit: auditEntries}
	return s
}

// IssueRefund is staff refunding an order through Stripe. It takes the pool and
// opens its own short transactions because it calls Stripe in the middle: read
// and check, then the refund with no transaction open, then write the result.
//
// It refunds what is left of an order's charge and marks the order
// refunded. Stripe is only asked once canRefundOrder agrees.
//
// Idempotency. The Stripe call carries a key so a retry whose answer was lost
// (a timeout) gets the first answer back instead of a second refund. Stripe
// stores the answer to a key for 24 hours, errors included, so the key cannot
// be a plain function of the order: a retry after Stripe really said no would
// be told no again, from cache. It is therefore keyed on the number of times
// Stripe has answered no before (recorded as order.refund_failed): the same
// key until Stripe actually answers, a fresh one after. A refund of the
// remainder after a partial refund asks Stripe for "whatever is left", so it is
// a new request whatever key it carries; and a repeat of a settled refund is
// refused by Stripe itself.
//
// The customer's email is queued with the Stripe refund id, which is the same
// id the charge.refunded webhook queues it under, so one mail goes whichever
// of the two finishes first.
func (s *OrderService) IssueRefund(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, actor Actor) error {
	// Phase 1: read, and check the refund is allowed before Stripe hears of it.
	var (
		order    *domain.Order
		failures int
	)
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		order, err = s.GetOrderAsStaff(ctx, tx, id)
		if err != nil {
			return err
		}
		action, resourceType := audit.AuditOrderRefundFailed, "order"
		failures, err = s.refunds.audit.Count(ctx, tx, store.AuditFilter{
			Action: &action, ResourceType: &resourceType, ResourceID: &id,
		})
		return err
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOrderNotFound
		}
		return err
	}

	if order.StripePaymentIntentID == nil || *order.StripePaymentIntentID == "" ||
		!canRefundOrder(order.Status, order.PaymentStatus) {
		return ErrOrderNotRefundable
	}

	// Phase 2: the refund itself, outside any transaction.
	res, err := s.refunds.provider.Refund(ctx, payments.RefundRequest{
		PaymentIntentID: *order.StripePaymentIntentID,
		IdempotencyKey:  fmt.Sprintf("hiri-order-refund-%s-%d", id, failures),
	})
	if err != nil {
		if payments.ReachedStripe(err) {
			// Stripe answered no. Remember it so the next attempt gets a new
			// key; best effort, the staff member sees the error either way.
			_ = store.Tx(ctx, pool, func(tx pgx.Tx) error {
				return s.RecordRefundFailed(ctx, tx, id, err.Error(), actor)
			})
		}
		return fmt.Errorf("stripe refund: %w", err)
	}

	// Phase 3: record it. If the webhook got here first the order is already
	// refunded and this is still a success.
	return store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return s.CompleteAdminRefund(ctx, tx, id, res.ID, int(res.AmountCents), actor)
	})
}
