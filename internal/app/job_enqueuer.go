package app

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// JobEnqueuer enqueues background jobs that originate from inside a service
// transaction. The interface lives in app (rather than importing jobs
// directly) to avoid an import cycle — jobs imports app for the services it
// wraps. The concrete implementation lives in the jobs package and is
// injected at wiring time via With* setters.
type JobEnqueuer interface {
	EnqueueRenewalReceipt(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID) error
	// EnqueuePastDueNotice and EnqueueSubscriptionEnded send one mail for every
	// subscription a failed charge covered. subscriptionIDs is never empty.
	EnqueuePastDueNotice(ctx context.Context, tx pgx.Tx, subscriptionIDs []uuid.UUID, customerID uuid.UUID, stage int) error
	EnqueueSubscriptionEnded(ctx context.Context, tx pgx.Tx, subscriptionIDs []uuid.UUID, customerID uuid.UUID) error
	EnqueueOrderConfirm(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID) error
	// EnqueueOrderUpdated emails the customer their order as it stands after
	// staff revised its lines.
	EnqueueOrderUpdated(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID) error
	EnqueueOrderShipped(ctx context.Context, tx pgx.Tx, orderID, customerID, shipmentID uuid.UUID) error
	EnqueueOrderReadyForPickup(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID) error
	EnqueueOrderOutForDelivery(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID) error
	// EnqueueFirstDelivery schedules a new member's "Your coffee's here"
	// email for at. It is asked for more than once per order; the send is
	// claimed, so only one goes.
	EnqueueFirstDelivery(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID, at time.Time) error
	EnqueueInvoicePaid(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID) error
	EnqueueInvoicePastDue(ctx context.Context, tx pgx.Tx, orderID, customerID uuid.UUID, stage int, dueDate time.Time) error
	// EnqueueAnnouncementDispatch schedules an announcement's audience fan-out.
	// A zero sendAt means immediately.
	EnqueueAnnouncementDispatch(ctx context.Context, tx pgx.Tx, announcementID uuid.UUID, sendAt time.Time) error
	EnqueueAnnouncementSend(ctx context.Context, tx pgx.Tx, announcementID, customerID uuid.UUID) error
	// EnqueueServiceTicketOpened notifies staff that a wholesale customer
	// reported a broken machine. urgent skips the quiet-hours deferral, which
	// is what a machine that is down right now is for.
	EnqueueServiceTicketOpened(ctx context.Context, tx pgx.Tx, ticketID uuid.UUID, urgent bool) error
}
