package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/platform/payments"
)

// Checkout's marketing-email box rides on the payment intent, and the order's
// confirmation queues the listmonk subscribe — once, and only when the box
// was left checked.

func (f checkoutCouponFixture) postIntentOptIn(t *testing.T, d *Deps, optIn bool) {
	t.Helper()
	body, err := json.Marshal(checkoutPaymentIntentRequest{
		CartID:         f.cartID.String(),
		AddressID:      f.addressID.String(),
		CustomerID:     f.customer.ID.String(),
		MarketingOptIn: optIn,
	})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, "/api/checkout/payment-intent", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.handleCheckoutPaymentIntent(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func postConfirm(t *testing.T, d *Deps, piID string) {
	t.Helper()
	body, err := json.Marshal(checkoutConfirmRequest{PaymentIntentID: piID})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, "/api/checkout/confirm", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.handleCheckoutConfirm(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func newsletterJobCount(t *testing.T, customerID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, testPool.QueryRow(context.Background(), `
		SELECT count(*) FROM river_job
		WHERE kind = 'newsletter_subscribe' AND args->>'customer_id' = $1`, customerID.String()).Scan(&n))
	return n
}

func TestCheckoutPaymentIntent_CarriesMarketingOptIn(t *testing.T) {
	tests := []struct {
		name  string
		optIn bool
		want  string
	}{
		{"box left checked", true, "true"},
		{"box unchecked, or a bundle that predates it", false, "false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newCheckoutCouponFixture(t)
			d, fake := newCheckoutPaymentDeps(t)
			f.postIntentOptIn(t, d, tt.optIn)
			req, ok := fake.lastIntent()
			require.True(t, ok, "no intent was created")
			assert.Equal(t, tt.want, req.Metadata[marketingOptInKey])
		})
	}
}

func TestCheckoutConfirm_QueuesNewsletterSubscribe(t *testing.T) {
	tests := []struct {
		name    string
		optIn   bool
		status  payments.PaymentIntentStatus
		wantJob int
	}{
		{"card payment, box checked", true, payments.PaymentIntentStatusSucceeded, 1},
		{"Klarna still processing, box checked", true, payments.PaymentIntentStatusProcessing, 1},
		{"box unchecked", false, payments.PaymentIntentStatusSucceeded, 0},
		{"box unchecked, processing", false, payments.PaymentIntentStatusProcessing, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newCheckoutCouponFixture(t)
			d, fake := newCheckoutPaymentDeps(t)
			withRiver(t, d)
			f.postIntentOptIn(t, d, tt.optIn)
			fake.intentStatus = tt.status
			piID := fake.lastIntentID()

			postConfirm(t, d, piID)
			assert.Equal(t, tt.wantJob, newsletterJobCount(t, f.customer.ID))

			// The confirm endpoint is idempotent and the browser may call it
			// again; the subscribe must not be queued twice.
			postConfirm(t, d, piID)
			assert.Equal(t, tt.wantJob, newsletterJobCount(t, f.customer.ID), "a repeated confirm queued another subscribe")
		})
	}
}
