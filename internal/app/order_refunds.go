package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
)

// StripeRefund is what a charge.refunded event says happened, boiled down.
type StripeRefund struct {
	// RefundID is the Stripe refund this event fired for. It is the key that
	// makes the customer's email go once however the refund is learned of.
	RefundID string
	// AmountCents is this refund alone, not the running total.
	AmountCents int
	// TotalRefundedCents is everything refunded on the charge so far, this
	// refund included; ChargeAmountCents is what the charge took.
	TotalRefundedCents int
	ChargeAmountCents  int
	// Full is true once the whole charge is back with the customer.
	Full bool
}

// ApplyStripeRefund records a refund Stripe reports on the order paid by
// intentID. It is safe to repeat: the order row is locked, state is only moved
// when it is not already there, and the confirmation email is deduplicated on
// the refund id.
//
// Only a refund of the whole charge moves the order to refunded. A partial
// refund leaves status, payment status and fulfillment alone, so the order
// still ships and can still be refunded for the rest (canRefundOrder wants it
// captured, which is also why PaymentStatusPartial is not used here). It gets
// an audit record carrying the amounts, and the customer gets the email.
//
// Returns ErrOrderNotFound when no order was paid by intentID.
func (s *OrderService) ApplyStripeRefund(ctx context.Context, tx pgx.Tx, intentID string, r StripeRefund, actor Actor) error {
	order, err := s.orders.GetOrderByStripePaymentIntentIDForUpdate(ctx, tx, intentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOrderNotFound
		}
		return fmt.Errorf("get order by PI for refund: %w", err)
	}

	if r.Full {
		if order.PaymentStatus != domain.PaymentStatusRefunded {
			if _, err := s.UpdatePaymentStatus(ctx, tx, order.ID, domain.PaymentStatusRefunded, actor); err != nil {
				return fmt.Errorf("update payment status refunded: %w", err)
			}
		}
		// Mirror the admin refund flow: the order itself goes to refunded so
		// the admin UI reflects it.
		if order.Status != domain.OrderStatusRefunded {
			if _, err := s.UpdateOrderStatus(ctx, tx, order.ID, domain.OrderStatusRefunded, actor); err != nil {
				return fmt.Errorf("update order status refunded: %w", err)
			}
		}
	} else if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditOrderPartiallyRefunded,
		ResourceType: "order",
		ResourceID:   order.ID,
		Metadata: map[string]any{
			"refund_id":            r.RefundID,
			"refund_amount":        r.AmountCents,
			"total_refunded":       r.TotalRefundedCents,
			"charge_amount":        r.ChargeAmountCents,
			"remaining_refundable": r.ChargeAmountCents - r.TotalRefundedCents,
		},
	}); err != nil {
		return fmt.Errorf("audit order partially refunded: %w", err)
	}

	return s.enqueueRefundEmail(ctx, tx, order, r.RefundID, r.AmountCents)
}

// CompleteAdminRefund finishes a refund staff made through Stripe: it moves
// the order to refunded, audited to the staff member, and queues the customer's
// email. The Stripe call has already happened and is not repeated here.
//
// The order row is locked, because the charge.refunded webhook for this same
// refund is racing to write the same state. If it got there first the order is
// already refunded, which is the outcome the caller wanted: this is a success,
// and the email is still asked for, under the same refund id, so exactly one
// goes whichever path lands first.
func (s *OrderService) CompleteAdminRefund(ctx context.Context, tx pgx.Tx, id uuid.UUID, refundID string, amountCents int, actor Actor) error {
	order, err := s.orders.GetOrderByIDForUpdate(ctx, tx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOrderNotFound
		}
		return fmt.Errorf("get order for refund: %w", err)
	}

	if order.Status != domain.OrderStatusRefunded || order.PaymentStatus != domain.PaymentStatusRefunded {
		if _, err := s.RefundOrder(ctx, tx, id, actor); err != nil {
			return err
		}
	}

	return s.enqueueRefundEmail(ctx, tx, order, refundID, amountCents)
}

// RecordRefundFailed notes that Stripe refused a refund staff asked for. The
// count of these is part of the next attempt's idempotency key.
func (s *OrderService) RecordRefundFailed(ctx context.Context, tx pgx.Tx, id uuid.UUID, reason string, actor Actor) error {
	return s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditOrderRefundFailed,
		ResourceType: "order",
		ResourceID:   id,
		Metadata:     map[string]any{"reason": reason},
	})
}

func (s *OrderService) enqueueRefundEmail(ctx context.Context, tx pgx.Tx, order *domain.Order, refundID string, amountCents int) error {
	// A guest order has nobody to write to. Without an enqueuer wired (older
	// test setups) there is nothing that could.
	if order.CustomerID == nil || s.enqueuer == nil {
		return nil
	}
	if err := s.enqueuer.EnqueueRefundConfirmation(ctx, tx, order.ID, *order.CustomerID, refundID, amountCents); err != nil {
		return fmt.Errorf("enqueue refund confirmation email: %w", err)
	}
	return nil
}
