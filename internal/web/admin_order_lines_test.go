package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// The change-lines page end to end: the form shows the order, Review prices
// the change without writing, and Save writes exactly what was reviewed.

func orderLinesDeps() *Deps {
	d := newTestDeps()
	customers := store.NewCustomerStore()
	d.CustomerService = app.NewCustomerService(customers, audit.NewAuditWriter(), metrics.NewRegistry())
	d.OrderRevisionService = app.NewOrderRevisionService(store.NewOrderStore(nil), customers, store.NewCatalogStore(),
		store.NewSettingsStore(), store.NewInvoiceStore(), d.PricingService, audit.NewAuditWriter())
	return d
}

type committedLinesOrder struct {
	order        *domain.Order
	line         uuid.UUID
	small, large uuid.UUID
}

// committedWholesaleOrder is ten 3lb bags that should have been 5lb,
// committed so the handlers' own transactions can see it.
func committedWholesaleOrder(t *testing.T) committedLinesOrder {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck

	c := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, c.ID)
	p := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Cloud 9"))
	small := testutil.CreateVariant(t, tx, p.ID, testutil.WithSKU("T-C9-3LB-"+uuid.NewString()[:6]))
	large := testutil.CreateVariant(t, tx, p.ID, testutil.WithSKU("T-C9-5LB-"+uuid.NewString()[:6]))
	testutil.SetBasePriceForVariant(t, tx, small.ID, 3750, "USD")
	testutil.SetBasePriceForVariant(t, tx, large.ID, 6250, "USD")
	order := testutil.CreateOrder(t, tx, c.ID, addr.ID, addr.ID,
		testutil.WithOrderChannel(domain.OrderChannelWholesale),
		testutil.WithPaymentStatus(domain.PaymentStatusPendingInvoice),
		testutil.WithShippingMethod(domain.ShippingMethodPickup),
		testutil.WithOrderTotals(37500, 0, 0, 0, 37500))
	li, err := store.NewOrderStore(nil).CreateLineItem(ctx, tx, store.CreateLineItemParams{
		OrderID: order.ID, VariantID: small.ID, Quantity: 10, UnitPrice: 3750, Subtotal: 37500, Total: 37500,
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	t.Cleanup(func() {
		bg := context.Background()
		_, _ = testPool.Exec(bg, `DELETE FROM audit_log WHERE resource_id = $1`, order.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM orders WHERE id = $1`, order.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM addresses WHERE customer_id = $1`, c.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM customers WHERE id = $1`, c.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM products WHERE id = $1`, p.ID)
	})
	return committedLinesOrder{order: order, line: li.ID, small: small.ID, large: large.ID}
}

func postOrderLines(t *testing.T, d *Deps, orderID uuid.UUID, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/admin/orders/"+orderID.String()+"/lines", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetPathValue("id", orderID.String())
	w := httptest.NewRecorder()
	d.handleAdminOrderLinesSubmit(w, r)
	return w
}

// swapForm is the form as the browser sends it: the one line switched to the
// 5lb bag, and the blank add row.
func swapForm(o committedLinesOrder, intent string) url.Values {
	return url.Values{
		"line_id":    {o.line.String(), ""},
		"variant_id": {o.large.String(), ""},
		"quantity":   {"10", ""},
		"unit_price": {"", ""},
		"intent":     {intent},
	}
}

var fingerprintRE = regexp.MustCompile(`name="fingerprint" value="([0-9a-f]+)"`)

func TestAdminOrderLines_ReviewThenSave(t *testing.T) {
	d := orderLinesDeps()
	o := committedWholesaleOrder(t)

	// The form.
	r := httptest.NewRequest(http.MethodGet, "/admin/orders/"+o.order.ID.String()+"/lines", nil)
	r.SetPathValue("id", o.order.ID.String())
	w := httptest.NewRecorder()
	d.handleAdminOrderLinesEdit(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Cloud 9")

	// Review: priced, nothing written.
	w = postOrderLines(t, d, o.order.ID, swapForm(o, "review"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := w.Body.String()
	assert.Contains(t, body, "$625.00")
	assert.Contains(t, body, "Save — new total $625.00")
	m := fingerprintRE.FindStringSubmatch(body)
	require.Len(t, m, 2, "review renders a fingerprint to save against")

	var variant uuid.UUID
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT variant_id FROM line_items WHERE id = $1`, o.line).Scan(&variant))
	assert.Equal(t, o.small, variant, "review writes nothing")

	// Save what was reviewed.
	form := swapForm(o, "save")
	form.Set("fingerprint", m[1])
	w = postOrderLines(t, d, o.order.ID, form)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Location"), "New+total+%24625.00")

	var total int
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT total FROM orders WHERE id = $1`, o.order.ID).Scan(&total))
	assert.Equal(t, 62500, total)
}

func TestAdminOrderLines_SaveWithoutMatchingReviewIsRefused(t *testing.T) {
	d := orderLinesDeps()
	o := committedWholesaleOrder(t)

	form := swapForm(o, "save")
	form.Set("fingerprint", "not-what-was-reviewed")
	w := postOrderLines(t, d, o.order.ID, form)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := w.Body.String()
	assert.Contains(t, body, "the order changed since you reviewed it")
	assert.Regexp(t, fingerprintRE, body, "a fresh review comes back, ready to save")

	var total int
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT total FROM orders WHERE id = $1`, o.order.ID).Scan(&total))
	assert.Equal(t, 37500, total, "nothing saved")
}

func TestAdminOrderLines_RetailOrderSentBack(t *testing.T) {
	d := orderLinesDeps()
	o := committedWholesaleOrder(t)
	_, err := testPool.Exec(context.Background(), `UPDATE orders SET channel = 'retail', payment_status = 'captured' WHERE id = $1`, o.order.ID)
	require.NoError(t, err)

	r := httptest.NewRequest(http.MethodGet, "/admin/orders/"+o.order.ID.String()+"/lines", nil)
	r.SetPathValue("id", o.order.ID.String())
	w := httptest.NewRecorder()
	d.handleAdminOrderLinesEdit(w, r)

	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "/admin/orders/"+o.order.ID.String())
}

func TestAdminOrderLines_TypedPriceShippingAndBadAmount(t *testing.T) {
	d := orderLinesDeps()
	o := committedWholesaleOrder(t)

	form := swapForm(o, "review")
	form["unit_price"] = []string{"$60.00", ""}
	form.Set("shipping", "15")
	body := postOrderLines(t, d, o.order.ID, form).Body.String()
	assert.Contains(t, body, "Save — new total $615.00")
	assert.Contains(t, body, `value="$60.00"`, "the form keeps what was typed")

	form["unit_price"] = []string{"sixty", ""}
	body = postOrderLines(t, d, o.order.ID, form).Body.String()
	assert.Contains(t, body, dollarsMessage)
	assert.NotRegexp(t, fingerprintRE, body, "nothing to save until it reads")
}
