package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
)

// The new-order page end to end: find the customer, review the order, save
// what was reviewed, and make only one order of it.

func orderNewDeps() *Deps {
	d := orderLinesDeps()
	d.OrderEntryService = app.NewOrderEntryService(d.OrderRevisionService, d.CustomerService, store.NewShippingStore(), time.UTC)
	d.CheckoutService = app.NewCheckoutService(store.NewOrderStore(nil), store.NewCustomerStore(), store.NewDiscountStore(),
		store.NewSettingsStore(), store.NewShippingStore(), nil, d.PricingService, audit.NewAuditWriter(), metrics.NewRegistry())
	return d
}

func postOrderNew(d *Deps, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/admin/orders/new", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	d.handleAdminOrderCreate(w, r)
	return w
}

func TestAdminOrderNew_ReviewSaveOnce(t *testing.T) {
	ctx := context.Background()
	d := orderNewDeps()
	o := committedWholesaleOrder(t) // for its customer, address and catalog
	customerID := o.order.CustomerID.String()

	r := httptest.NewRequest(http.MethodGet, "/admin/orders/new?customer="+customerID, nil)
	w := httptest.NewRecorder()
	d.handleAdminOrderNew(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Cloud 9")
	assert.Contains(t, w.Body.String(), o.order.ShippingAddressID.String(), "saved addresses are offered")

	ref := app.NewOrderEntryRef()
	form := url.Values{
		"ref":                {ref},
		"customer_id":        {customerID},
		"channel":            {"retail"},
		"fulfillment_method": {"pickup"},
		"address":            {o.order.ShippingAddressID.String()},
		"line_id":            {"", ""},
		"variant_id":         {o.large.String(), ""},
		"quantity":           {"2", ""},
		"unit_price":         {"50", ""},
		"payment":            {"unpaid"},
		"intent":             {"review"},
	}
	w = postOrderNew(d, form)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Save order — $100.00")
	m := fingerprintRE.FindStringSubmatch(w.Body.String())
	require.Len(t, m, 2)
	var n int
	count := func() int {
		require.NoError(t, testPool.QueryRow(ctx, `SELECT count(*) FROM orders WHERE number = $1`, "ORD-"+ref).Scan(&n))
		return n
	}
	assert.Zero(t, count(), "review writes nothing")

	form.Set("intent", "save")
	form.Set("fingerprint", m[1])
	w = postOrderNew(d, form)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	var id uuid.UUID
	require.NoError(t, testPool.QueryRow(ctx, `SELECT id FROM orders WHERE number = $1`, "ORD-"+ref).Scan(&id))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM audit_log WHERE resource_id = $1`, id)
		_, _ = testPool.Exec(context.Background(), `DELETE FROM orders WHERE id = $1`, id)
	})
	assert.Contains(t, w.Header().Get("Location"), id.String())

	// The double click.
	w = postOrderNew(d, form)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Location"), id.String())
	assert.Contains(t, w.Header().Get("Location"), "already+saved")
	assert.Equal(t, 1, count())
}

func TestAdminOrderNew_ProblemsComeBackOnTheForm(t *testing.T) {
	d := orderNewDeps()
	form := url.Values{
		"ref":                 {app.NewOrderEntryRef()},
		"customer_email":      {"new-person@example.com"},
		"customer_first_name": {"New"},
		"channel":             {"retail"},
		"fulfillment_method":  {"shipped"},
		"address":             {"new"},
		"intent":              {"review"},
	}
	w := postOrderNew(d, form)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Pick a customer, or give an email")
	assert.Contains(t, w.Body.String(), "new-person@example.com", "the form keeps what was typed")
	assert.NotRegexp(t, fingerprintRE, w.Body.String())
}

func TestAdminOrderNew_CustomerSearch(t *testing.T) {
	d := orderNewDeps()
	o := committedWholesaleOrder(t)
	c := o.order.CustomerID.String()
	var email string
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT email FROM customers WHERE id = $1`, c).Scan(&email))

	search := func(q string) string {
		r := httptest.NewRequest(http.MethodGet, "/admin/orders/new/customers?q="+url.QueryEscape(q), nil)
		w := httptest.NewRecorder()
		d.handleAdminOrderNewCustomers(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	assert.Contains(t, search(email), "/admin/orders/new?customer="+c)
	assert.Contains(t, search("nobody-by-this-name"), "No customer matches")
	assert.Empty(t, strings.TrimSpace(search(" ")))
}
