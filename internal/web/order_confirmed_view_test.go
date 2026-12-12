package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

func newConfirmationDeps() *Deps {
	d := newTestDeps()
	d.CustomerService = app.NewCustomerService(store.NewCustomerStore(), audit.NewAuditWriter(), metrics.NewRegistry())
	d.DiscountService = app.NewDiscountService(store.NewDiscountStore(), audit.NewAuditWriter(), metrics.NewRegistry())
	d.OrderActionSigner = auth.NewOrderActionSigner("test-secret")
	d.BaseURL = "https://shop.example"
	return d
}

// committedBuyerOrder is a placed order and its buyer, committed so the
// handler's own transaction can see them.
func committedBuyerOrder(t *testing.T) (*domain.Order, *domain.Customer) {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	c := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, c.ID)
	order := testutil.CreateOrder(t, tx, c.ID, addr.ID, addr.ID)
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = testPool.Exec(bg, `DELETE FROM audit_log WHERE resource_id = $1`, order.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM orders WHERE id = $1`, order.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM addresses WHERE customer_id = $1`, c.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM customers WHERE id = $1`, c.ID)
	})
	return order, c
}

// buyerCookies are the cookies the checkout's confirm response sets.
func buyerCookies(d *Deps, order *domain.Order) []*http.Cookie {
	w := httptest.NewRecorder()
	d.setConfirmationCookies(w, order.ID, order.Number)
	return w.Result().Cookies()
}

func getConfirmed(d *Deps, number string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/order/confirmed?number="+url.QueryEscape(number), nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	d.handleOrderConfirmed(w, r)
	return w
}

func postHeardAbout(d *Deps, answer string, cookies []*http.Cookie, htmx bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/order/heard-about", strings.NewReader(url.Values{"heard_about": {answer}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		r.Header.Set("HX-Request", "true")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	d.handleOrderHeardAbout(w, r)
	return w
}

func TestOrderConfirmedPage(t *testing.T) {
	d := newConfirmationDeps()
	order, buyer := committedBuyerOrder(t)

	t.Run("the spec's page for anyone with the number", func(t *testing.T) {
		w := getConfirmed(d, order.Number, nil)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "You&rsquo;re in.")
		assert.Contains(t, body, "A confirmation is on its way to your inbox.")
		assert.Contains(t, body, "We roast your coffee.")
		assert.Contains(t, body, "It ships within 1 to 3 business days.")
		assert.Contains(t, body, "You get a tracking email the moment it leaves.")
		assert.Contains(t, body, `href="/catalog"`)
		// Vary comes from the storefront's varyHXRequest middleware.
		rv := httptest.NewRecorder()
		varyHXRequest(http.HandlerFunc(d.handleOrderConfirmed)).ServeHTTP(rv,
			httptest.NewRequest(http.MethodGet, "/order/confirmed?number="+url.QueryEscape(order.Number), nil))
		assert.Equal(t, []string{"HX-Request"}, rv.Header().Values("Vary"), "once, not twice")
		// Nothing that names the buyer.
		assert.NotContains(t, body, buyer.Email)
		assert.NotContains(t, body, "Where did you hear about us?")
	})

	t.Run("the paying browser sees its email and the question", func(t *testing.T) {
		body := getConfirmed(d, order.Number, buyerCookies(d, order)).Body.String()
		assert.Contains(t, body, buyer.Email)
		assert.Contains(t, body, "Where did you hear about us?")
		for _, o := range domain.HeardAboutOptions {
			assert.Contains(t, body, `value="`+string(o.Value)+`"`)
		}
		// Not a signup, so no referral block.
		assert.NotContains(t, body, "Know somebody")
	})

	t.Run("a buyer's cookie doesn't open another order's page", func(t *testing.T) {
		other, otherBuyer := committedBuyerOrder(t)
		body := getConfirmed(d, other.Number, buyerCookies(d, order)).Body.String()
		assert.NotContains(t, body, otherBuyer.Email)
		assert.NotContains(t, body, buyer.Email)
		assert.NotContains(t, body, "Where did you hear about us?")
	})

	t.Run("a forged cookie is ignored", func(t *testing.T) {
		forged := auth.NewOrderActionSigner("other-secret").SignFor(auth.OrderActionViewConfirmation, order.ID, time.Now(), auth.ConfirmationViewTTL)
		body := getConfirmed(d, order.Number, []*http.Cookie{{Name: confirmViewCookieName, Value: forged}}).Body.String()
		assert.NotContains(t, body, buyer.Email)
	})
}

func TestPurchaseDataNeedsTheSignedToken(t *testing.T) {
	d := newConfirmationDeps()
	order, _ := committedBuyerOrder(t)

	// rr_last_order is a plain order number anyone can set.
	forged := []*http.Cookie{{Name: lastOrderCookieName, Value: order.Number}}
	assert.NotContains(t, getConfirmed(d, order.Number, forged).Body.String(), `id="ga-purchase-data"`)

	// The buyer's own cookies unlock it.
	assert.Contains(t, getConfirmed(d, order.Number, buyerCookies(d, order)).Body.String(), `id="ga-purchase-data"`)
}

func TestConfirmationCookies(t *testing.T) {
	d := newConfirmationDeps()
	order, _ := committedBuyerOrder(t)
	var view *http.Cookie
	for _, c := range buyerCookies(d, order) {
		if c.Name == confirmViewCookieName {
			view = c
		}
	}
	require.NotNil(t, view)
	assert.True(t, view.HttpOnly, "script on the page can't read it")
	assert.Equal(t, "/order", view.Path)
	assert.Equal(t, 86400, view.MaxAge)

	t.Run("no secret, no view cookie, no buyer parts", func(t *testing.T) {
		d2 := newConfirmationDeps()
		d2.OrderActionSigner = auth.NewOrderActionSigner("")
		for _, c := range buyerCookies(d2, order) {
			assert.NotEqual(t, confirmViewCookieName, c.Name)
		}
	})
}

func TestOrderHeardAbout(t *testing.T) {
	d := newConfirmationDeps()
	order, _ := committedBuyerOrder(t)
	cookies := buyerCookies(d, order)

	stored := func() string {
		var v *string
		require.NoError(t, testPool.QueryRow(context.Background(), `SELECT heard_about FROM orders WHERE id = $1`, order.ID).Scan(&v))
		if v == nil {
			return ""
		}
		return *v
	}

	t.Run("only the paying browser can answer", func(t *testing.T) {
		w := postHeardAbout(d, "tiktok", nil, false)
		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.Empty(t, stored())
	})

	t.Run("an answer off the list is refused", func(t *testing.T) {
		w := postHeardAbout(d, "radio", cookies, false)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Empty(t, stored())

		// From the page, htmx keeps the chips and shows the toast.
		w = postHeardAbout(d, "radio", cookies, true)
		assert.Equal(t, "none", w.Header().Get("HX-Reswap"))
		assert.Contains(t, w.Body.String(), "pick one of the answers")
		assert.Empty(t, stored())
	})

	t.Run("a chip tap is stored, audited and thanked", func(t *testing.T) {
		w := postHeardAbout(d, "tiktok", cookies, true)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "Thanks. Noted: TikTok.")
		assert.Equal(t, "tiktok", stored())

		var n int
		require.NoError(t, testPool.QueryRow(context.Background(),
			`SELECT count(*) FROM audit_log WHERE resource_id = $1 AND action = $2`,
			order.ID, audit.AuditOrderHeardAboutRecorded).Scan(&n))
		assert.Equal(t, 1, n)
	})

	t.Run("the page then shows the thanks, not the chips", func(t *testing.T) {
		body := getConfirmed(d, order.Number, cookies).Body.String()
		assert.Contains(t, body, "Thanks. Noted: TikTok.")
		assert.NotContains(t, body, "Where did you hear about us?")
	})
}

func TestLocalRunDay(t *testing.T) {
	// A date column: midnight UTC. 2026-12-14 is a Monday.
	day := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, "Monday", localRunDay(&domain.Order{ShippingMethod: domain.ShippingMethodLocalDelivery, ScheduledDeliveryDate: &day}))
	assert.Equal(t, "", localRunDay(&domain.Order{ShippingMethod: domain.ShippingMethodShipped, ScheduledDeliveryDate: &day}))
	assert.Equal(t, "", localRunDay(&domain.Order{ShippingMethod: domain.ShippingMethodLocalDelivery}))
}
