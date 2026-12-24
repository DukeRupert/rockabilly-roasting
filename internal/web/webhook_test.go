package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/store"
)

// eventVerifier is a payments.Provider that accepts any signature and reports
// the event the test names. Embedded and nil otherwise, so any other call panics.
type eventVerifier struct {
	payments.Provider
	event payments.WebhookEvent
}

func (v eventVerifier) ConstructWebhookEvent([]byte, string) (*payments.WebhookEvent, error) {
	e := v.event
	return &e, nil
}

func newWebhookDeps(t *testing.T, event payments.WebhookEvent) *Deps {
	t.Helper()
	d := newTestDeps()
	d.Metrics = metrics.NewRegistry()
	d.PaymentProvider = eventVerifier{event: event}
	d.WebhookService = app.NewWebhookService(store.NewWebhookStore())
	withRiver(t, d)
	return d
}

func postStripeWebhook(d *Deps) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/webhooks/stripe", strings.NewReader(`{}`))
	r.Header.Set("Stripe-Signature", "t=1,v1=x")
	w := httptest.NewRecorder()
	d.handleStripeWebhook(w, r)
	return w
}

func webhookRows(t *testing.T, eventID string) (events, jobs int) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, testPool.QueryRow(ctx, `SELECT count(*) FROM webhook_events WHERE event_id = $1`, eventID).Scan(&events))
	require.NoError(t, testPool.QueryRow(ctx, `
		SELECT count(*) FROM river_job j JOIN webhook_events e ON e.id::text = j.args->>'webhook_event_id'
		WHERE j.kind = 'stripe_webhook_event' AND e.event_id = $1`, eventID).Scan(&jobs))
	return events, jobs
}

func TestStripeWebhook_StoresEventAndJobTogetherAndAnswers200(t *testing.T) {
	eventID := "evt_" + uuid.NewString()
	d := newWebhookDeps(t, payments.WebhookEvent{ID: eventID, Type: payments.EventChargeRefunded, Data: []byte(`{"payment_intent":"pi_x"}`)})

	require.Equal(t, http.StatusOK, postStripeWebhook(d).Code)
	events, jobs := webhookRows(t, eventID)
	assert.Equal(t, 1, events)
	assert.Equal(t, 1, jobs)

	// Stripe resends it: still 200, still one event and one job.
	require.Equal(t, http.StatusOK, postStripeWebhook(d).Code)
	events, jobs = webhookRows(t, eventID)
	assert.Equal(t, 1, events)
	assert.Equal(t, 1, jobs)
}

func TestStripeWebhook_IfTheJobCannotBeQueuedNothingIsStoredAndStripeIsToldToResend(t *testing.T) {
	eventID := "evt_" + uuid.NewString()
	d := newWebhookDeps(t, payments.WebhookEvent{ID: eventID, Type: payments.EventChargeRefunded, Data: []byte(`{"payment_intent":"pi_x"}`)})
	// A River client that knows no job kinds refuses the insert.
	client, err := river.NewClient(riverpgxv5.New(testPool), &river.Config{Workers: river.NewWorkers()})
	require.NoError(t, err)
	d.RiverClient = client

	assert.Equal(t, http.StatusInternalServerError, postStripeWebhook(d).Code)
	events, _ := webhookRows(t, eventID)
	assert.Equal(t, 0, events, "the event row rolled back with the failed enqueue, so the resend is not a duplicate")
}

func TestStripeWebhook_AnEventNothingActsOnIsStoredProcessedWithoutAJob(t *testing.T) {
	eventID := "evt_" + uuid.NewString()
	d := newWebhookDeps(t, payments.WebhookEvent{ID: eventID, Type: "customer.created", Data: []byte(`{}`)})

	require.Equal(t, http.StatusOK, postStripeWebhook(d).Code)
	events, jobs := webhookRows(t, eventID)
	assert.Equal(t, 1, events)
	assert.Equal(t, 0, jobs)
	var processed bool
	require.NoError(t, testPool.QueryRow(context.Background(),
		`SELECT processed_at IS NOT NULL FROM webhook_events WHERE event_id = $1`, eventID).Scan(&processed))
	assert.True(t, processed)
}
