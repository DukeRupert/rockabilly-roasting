package jobs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/metrics"
)

// StripeWebhookWorker processes one stored Stripe event. It is thin: the
// handling lives in app.WebhookService, which owns the transaction, the row
// lock and the processed mark.
//
// A failure is returned, so River retries with backoff; the service has already
// written the reason on the webhook_events row. A payload that cannot be read
// is cancelled instead, since no retry will make it readable.
type StripeWebhookWorker struct {
	river.WorkerDefaults[StripeWebhookArgs]
	webhooks *app.WebhookService
	pool     *pgxpool.Pool
	metrics  *metrics.Registry
}

// NewStripeWebhookWorker creates a new worker.
func NewStripeWebhookWorker(webhooks *app.WebhookService, pool *pgxpool.Pool, m *metrics.Registry) *StripeWebhookWorker {
	return &StripeWebhookWorker{webhooks: webhooks, pool: pool, metrics: m}
}

// Work processes the event, counting the attempt's outcome after its
// transaction has settled.
func (w *StripeWebhookWorker) Work(ctx context.Context, job *river.Job[StripeWebhookArgs]) error {
	eventType, outcome, err := w.webhooks.ProcessStripeEvent(ctx, w.pool, job.Args.WebhookEventID)
	if w.metrics != nil && eventType != "" {
		w.metrics.StripeWebhooksProcessed.WithLabelValues(eventType, string(outcome)).Inc()
	}
	if err != nil {
		if errors.Is(err, app.ErrWebhookPayloadInvalid) {
			logWorkerFailure(ctx, "stripe_webhook_event", true, "webhook_event_id", job.Args.WebhookEventID, "error", err)
			return river.JobCancel(err)
		}
		return err
	}
	return nil
}
