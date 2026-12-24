package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/store"
)

// A shopper with an old checkout tab can pay a PaymentIntent whose order has
// since been cancelled. The confirm endpoints used to send that shopper to the
// confirmation page, with a cookie saying they were the buyer, as if the order
// had gone through. Money taken, nothing fulfilled. They now say the payment
// arrived and the order needs attention, and do none of the things a success
// does.

// cancelledOrderWithIntent places an order through the intent endpoint (opting
// in to marketing, so a wrongly-successful confirm would queue a subscribe)
// and cancels it, as the abandoned-order sweep or staff would.
func cancelledOrderWithIntent(t *testing.T, d *Deps, fake *fakePaymentProvider) (f checkoutCouponFixture, piID string) {
	t.Helper()
	f = newCheckoutCouponFixture(t)
	f.postIntentOptIn(t, d, true)
	piID = fake.lastIntentID()
	_, err := testPool.Exec(context.Background(),
		`UPDATE orders SET status = 'cancelled' WHERE stripe_payment_intent_id = $1`, piID)
	require.NoError(t, err)
	return f, piID
}

func orderRowByIntent(t *testing.T, piID string) (status, payment string) {
	t.Helper()
	require.NoError(t, testPool.QueryRow(context.Background(),
		`SELECT status, payment_status FROM orders WHERE stripe_payment_intent_id = $1`, piID).Scan(&status, &payment))
	return status, payment
}

func confirmRequest(t *testing.T, path, piID string) *http.Request {
	t.Helper()
	body, err := json.Marshal(checkoutConfirmRequest{PaymentIntentID: piID})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	return r
}

// assertNeedsAttention is everything the two confirm endpoints must say, and
// not do, for a payment that landed on a cancelled order.
func assertNeedsAttention(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "payment_needs_attention", body["code"])
	assert.Contains(t, body["error"], "info@rockabillyroasting.com")
	assert.Contains(t, body["error"], "received your payment")
	assert.NotContains(t, w.Body.String(), "redirect")
	assert.NotContains(t, w.Body.String(), "order_number")
	assert.Empty(t, w.Result().Cookies(), "no confirmation cookie, and the cart cookie is not cleared")
}

func TestCheckoutConfirm_PaymentOnCancelledOrderIsNotASuccess(t *testing.T) {
	for _, status := range []payments.PaymentIntentStatus{
		payments.PaymentIntentStatusSucceeded,
		payments.PaymentIntentStatusProcessing,
	} {
		t.Run(string(status), func(t *testing.T) {
			d, fake := newCheckoutPaymentDeps(t)
			withRiver(t, d)
			f, piID := cancelledOrderWithIntent(t, d, fake)
			fake.intentStatus = status

			w := httptest.NewRecorder()
			d.handleCheckoutConfirm(w, confirmRequest(t, "/api/checkout/confirm", piID))

			assertNeedsAttention(t, w)
			assert.Zero(t, newsletterJobCount(t, f.customer.ID), "a cancelled order must not subscribe the buyer")
			assert.Zero(t, testutil.ToFloat64(d.Metrics.CheckoutCompleted.WithLabelValues("retail")),
				"not counted as a completed checkout")
			assert.Equal(t, float64(1), testutil.ToFloat64(d.Metrics.CheckoutFailed.WithLabelValues("retail", "payment_on_cancelled_order")))

			orderStatus, payment := orderRowByIntent(t, piID)
			assert.Equal(t, "cancelled", orderStatus, "a cancelled order is never resurrected")
			assert.Equal(t, "awaiting", payment, "and the capture is not recorded against it")
		})
	}
}

func TestSubscribeConfirm_PaymentOnCancelledOrderIsNotASuccess(t *testing.T) {
	for _, status := range []payments.PaymentIntentStatus{
		payments.PaymentIntentStatusSucceeded,
		payments.PaymentIntentStatusProcessing,
	} {
		t.Run(string(status), func(t *testing.T) {
			d, fake := newCheckoutPaymentDeps(t)
			withRiver(t, d)
			_, piID := cancelledOrderWithIntent(t, d, fake)
			fake.intentStatus = status

			w := httptest.NewRecorder()
			d.handleSubscribeConfirm(w, confirmRequest(t, "/api/subscribe/confirm", piID))

			assertNeedsAttention(t, w)
			assert.Zero(t, testutil.ToFloat64(d.Metrics.CheckoutCompleted.WithLabelValues("subscribe")))
			orderStatus, payment := orderRowByIntent(t, piID)
			assert.Equal(t, "cancelled", orderStatus)
			assert.Equal(t, "awaiting", payment)
		})
	}
}

// The webhook got there first: the order is confirmed and captured. A browser
// confirming afterwards is the normal race and is a success.
func TestConfirm_AfterTheWebhookCapturedIsStillASuccess(t *testing.T) {
	d, fake := newCheckoutPaymentDeps(t)
	withRiver(t, d)
	f := newCheckoutCouponFixture(t)
	f.postIntentOptIn(t, d, true)
	piID := fake.lastIntentID()
	fake.intentStatus = payments.PaymentIntentStatusSucceeded

	require.NoError(t, store.Tx(context.Background(), testPool, func(tx pgx.Tx) error {
		_, transitioned, err := d.CheckoutService.ConfirmCheckoutPayment(context.Background(), tx, piID,
			app.Actor{Type: domain.AuditActorTypeSystem, Name: "webhook"})
		require.True(t, transitioned)
		return err
	}))

	for name, handle := range map[string]http.HandlerFunc{
		"retail":    d.handleCheckoutConfirm,
		"subscribe": d.handleSubscribeConfirm,
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handle(w, confirmRequest(t, "/confirm", piID))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var resp map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Contains(t, resp["redirect"], "/order/confirmed?number=")
			assert.NotEmpty(t, w.Result().Cookies(), "the buyer cookies are set")
		})
	}
}

// The payment-intent endpoint creates a Stripe intent with no sign-in, so it
// is limited per address like the subscribe one. 30 in ten minutes: a shopper
// recreates the intent on every method or coupon change.
func TestCheckoutPaymentIntent_IsRateLimitedPerIP(t *testing.T) {
	d, _ := newCheckoutPaymentDeps(t)
	d.RateLimiter = ratelimit.NewLimiter(ratelimit.NewMemoryStore(time.Minute))
	router := NewRouter(d)

	post := func(ip string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/checkout/payment-intent", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = ip + ":4000"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w.Code
	}

	ip := "203.0.113.77"
	for i := 0; i < ratelimit.CheckoutIPLimit; i++ {
		require.Equal(t, http.StatusBadRequest, post(ip), "attempt %d reaches the handler (and fails on the empty body)", i+1)
	}
	assert.Equal(t, http.StatusTooManyRequests, post(ip), "the next one from that address is refused")
	assert.Equal(t, http.StatusBadRequest, post("203.0.113.78"), "another address is unaffected")
}

// An address that belongs to someone else is answered exactly as one that does
// not exist, and nothing about it reaches Stripe.
func TestCheckoutPaymentIntent_ForeignAddressIsAnsweredAsMissing(t *testing.T) {
	d, fake := newCheckoutPaymentDeps(t)
	mine := newCheckoutCouponFixture(t)
	theirs := newCheckoutCouponFixture(t)

	post := func(addressID uuid.UUID) *httptest.ResponseRecorder {
		body, err := json.Marshal(checkoutPaymentIntentRequest{
			CartID:     mine.cartID.String(),
			AddressID:  addressID.String(),
			CustomerID: mine.customer.ID.String(),
		})
		require.NoError(t, err)
		r := httptest.NewRequest(http.MethodPost, "/api/checkout/payment-intent", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		d.handleCheckoutPaymentIntent(w, r)
		return w
	}

	foreign := post(theirs.addressID)
	missing := post(uuid.New())

	assert.Equal(t, http.StatusUnprocessableEntity, missing.Code, missing.Body.String())
	assert.Equal(t, missing.Code, foreign.Code)
	assert.JSONEq(t, missing.Body.String(), foreign.Body.String(), "one answer for both")
	assert.Zero(t, fake.intentCount(), "nothing was sent to Stripe for another customer's address")
	assert.Empty(t, fake.canceledIDs())

	// Their own address still works.
	own := post(mine.addressID)
	assert.Equal(t, http.StatusOK, own.Code, own.Body.String())
	assert.Equal(t, 1, fake.intentCount())
}
