package web

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/store"
)

const maxWebhookBodyBytes = 65536

// handleStripeWebhook receives Stripe webhook events. It verifies the
// signature, then stores the event and enqueues the River job that processes
// it in ONE transaction, and answers 200.
//
// The handler does no processing. If the transaction fails it answers 500 and
// Stripe resends the event (the insert is ON CONFLICT DO NOTHING, so a resend
// of an event that did commit is a harmless duplicate). If processing later
// fails, the job retries; a 200 here means "stored with a job", never "done".
// The old shape processed inline and answered 200 on failure, which left a
// failed event stuck behind a duplicate-skip with nothing to replay it.
//
// The handling itself is app.WebhookService.ProcessStripeEvent.
func (d *Deps) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.FromContext(ctx)

	payload, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes))
	if err != nil {
		logger.ErrorContext(ctx, "webhook: read body", "error", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	signature := r.Header.Get("Stripe-Signature")
	if signature == "" {
		http.Error(w, "missing signature", http.StatusBadRequest)
		return
	}

	event, err := d.PaymentProvider.ConstructWebhookEvent(payload, signature)
	if err != nil {
		logger.WarnContext(ctx, "webhook: invalid signature", "error", err)
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}

	logger.InfoContext(ctx, "webhook received", "event_id", event.ID, "type", event.Type)
	d.Metrics.StripeWebhooksReceived.WithLabelValues(event.Type).Inc()

	// Persist the event and its job together: a stored event always has a job
	// (or is stored already processed, for a type nothing acts on).
	var webhookEvent *domain.WebhookEvent
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		webhookEvent, txErr = d.WebhookService.PersistEvent(ctx, tx, "stripe", event.ID, event.Type, json.RawMessage(event.Data))
		if txErr != nil || webhookEvent == nil {
			return txErr
		}
		if !app.HandlesStripeEvent(event.Type) {
			return d.WebhookService.MarkProcessed(ctx, tx, webhookEvent.ID)
		}
		_, txErr = d.RiverClient.InsertTx(ctx, tx, jobs.StripeWebhookArgs{WebhookEventID: webhookEvent.ID}, nil)
		return txErr
	})
	if err != nil {
		logger.ErrorContext(ctx, "webhook: persist event", "event_id", event.ID, "error", err)
		recordRequestError(ctx, err, http.StatusInternalServerError)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// nil means a duplicate: an earlier delivery already stored it, with its job.
	if webhookEvent == nil {
		logger.InfoContext(ctx, "webhook: duplicate event, skipping", "event_id", event.ID)
		d.Metrics.StripeWebhooksProcessed.WithLabelValues(event.Type, string(app.WebhookAlreadyProcessed)).Inc()
	} else if !app.HandlesStripeEvent(event.Type) {
		d.Metrics.StripeWebhooksProcessed.WithLabelValues(event.Type, string(app.WebhookSucceeded)).Inc()
	}

	w.WriteHeader(http.StatusOK)
}
