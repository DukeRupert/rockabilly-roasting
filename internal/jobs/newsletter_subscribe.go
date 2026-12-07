package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/newsletter"
	"github.com/dukerupert/hiri/internal/store"
)

// NewsletterSubscribeWorker adds a checkout customer to the listmonk list.
// The listmonk call happens outside any transaction: the customer is read in
// its own short one first. The list is double opt-in, so listmonk emails the
// customer a confirmation link and sends nothing else until it is clicked.
type NewsletterSubscribeWorker struct {
	river.WorkerDefaults[NewsletterSubscribeArgs]
	customers  *app.CustomerService
	pool       *pgxpool.Pool
	newsletter *newsletter.Client
}

// NewNewsletterSubscribeWorker creates a NewsletterSubscribeWorker.
func NewNewsletterSubscribeWorker(customers *app.CustomerService, pool *pgxpool.Pool, nl *newsletter.Client) *NewsletterSubscribeWorker {
	return &NewsletterSubscribeWorker{customers: customers, pool: pool, newsletter: nl}
}

// Work subscribes the customer's email under their name. A customer who no
// longer exists, or an address listmonk refuses (malformed or blocklisted), is
// finished rather than retried: neither changes on a second attempt, and a
// blocklisted address must stay off the list. A transport failure or an
// unexpected status is returned for River to retry.
func (w *NewsletterSubscribeWorker) Work(ctx context.Context, job *river.Job[NewsletterSubscribeArgs]) error {
	var c *domain.Customer
	err := store.Tx(ctx, w.pool, func(tx pgx.Tx) error {
		var txErr error
		c, txErr = w.customers.GetCustomer(ctx, tx, job.Args.CustomerID)
		return txErr
	})
	if errors.Is(err, app.ErrCustomerNotFound) {
		slog.InfoContext(ctx, "newsletter subscribe skipped: customer gone",
			"customer_id", job.Args.CustomerID, "order_id", job.Args.OrderID, "river_job_id", job.ID)
		return nil
	}
	if err != nil {
		logWorkerFailure(ctx, job.Kind, false, "error", err,
			"customer_id", job.Args.CustomerID, "river_job_id", job.ID)
		return fmt.Errorf("newsletter subscribe: load customer: %w", err)
	}

	name := strings.TrimSpace(c.FirstName + " " + c.LastName)
	if err := w.newsletter.Subscribe(ctx, c.Email, name); err != nil {
		if errors.Is(err, newsletter.ErrRejected) {
			slog.InfoContext(ctx, "newsletter subscribe refused by listmonk",
				"error", err, "customer_id", c.ID, "order_id", job.Args.OrderID, "river_job_id", job.ID)
			return nil
		}
		logWorkerFailure(ctx, job.Kind, false, "error", err,
			"customer_id", c.ID, "river_job_id", job.ID)
		return fmt.Errorf("newsletter subscribe: %w", err)
	}
	return nil
}
