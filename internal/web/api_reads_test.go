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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/testutil"
)

// The API's read routes, as the shop computer's agent sees them. The data is
// committed, since each request opens its own transaction.

// agentRead sends a GET as a fresh agent account holding every read scope.
func agentRead(t *testing.T, d *Deps, path string) *httptest.ResponseRecorder {
	t.Helper()
	_, raw := scopedToken(t, d, commitStaff(t, domain.StaffRoleAgent),
		auth.PermViewOrders, auth.PermViewProducts, auth.PermViewAudit, auth.PermViewJobs)
	w := httptest.NewRecorder()
	NewRouter(d).ServeHTTP(w, apiRequest(http.MethodGet, path, raw))
	return w
}

func decodeAPI(t *testing.T, w *httptest.ResponseRecorder, v any) {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "application/json", w.Header().Get("Content-Type"))
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), v), w.Body.String())
}

// shopFixture is a wholesale account on NET 7 with a local delivery order
// invoiced in QuickBooks: two bags of one coffee, and a shipment whose label
// URL must never leave the server. A retail order sits beside it.
type shopFixture struct {
	customer  *domain.Customer
	product   *domain.Product
	variant   *domain.Variant
	wholesale *domain.Order
	retail    *domain.Order
	placedAt  time.Time
	labelURL  string
}

func commitShopFixture(t *testing.T) shopFixture {
	t.Helper()
	ctx := context.Background()
	staff := commitStaff(t, domain.StaffRoleAdmin)
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck

	// 9pm in Denver on 2 November is already 3 November in UTC: the due
	// date has to count from the shop's day, not UTC's.
	f := shopFixture{placedAt: time.Date(2026, 11, 3, 4, 0, 0, 0, time.UTC)}
	tag := uuid.NewString()[:8]
	f.customer = testutil.CreateCustomer(t, tx)
	_, err = tx.Exec(ctx, `UPDATE customers SET account_type = 'wholesale', wholesale_status = 'approved',
		company_name = $2, payment_terms_days = 7 WHERE id = $1`, f.customer.ID, "Diner "+tag)
	require.NoError(t, err)
	addr := testutil.CreateAddress(t, tx, f.customer.ID)
	f.product = testutil.CreateProduct(t, tx, testutil.WithProductTitle("Rebel Roast "+tag), testutil.WithProductSlug("rebel-"+tag))
	f.variant = testutil.CreateVariant(t, tx, f.product.ID, testutil.WithSKU("RR-"+tag))
	_, err = tx.Exec(ctx, `UPDATE variants SET weight_grams = 340 WHERE id = $1`, f.variant.ID)
	require.NoError(t, err)
	testutil.SetBasePriceForVariant(t, tx, f.variant.ID, 1600, "USD")

	f.wholesale = testutil.CreateOrder(t, tx, f.customer.ID, addr.ID, addr.ID,
		testutil.WithOrderChannel(domain.OrderChannelWholesale),
		testutil.WithOrderStatus(domain.OrderStatusProcessing),
		testutil.WithPaymentStatus(domain.PaymentStatusInvoiced),
		testutil.WithFulfillmentStatus(domain.FulfillmentStatusUnfulfilled),
		testutil.WithShippingMethod(domain.ShippingMethodLocalDelivery),
		testutil.WithPlacedAt(f.placedAt))
	_, err = tx.Exec(ctx, `UPDATE orders SET qb_invoice_id = '1042', qb_invoice_no = 'INV-1042', qb_synced_at = now(),
		scheduled_delivery_date = '2026-11-05' WHERE id = $1`, f.wholesale.ID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO line_items (order_id, variant_id, quantity, unit_price, subtotal, total)
		VALUES ($1, $2, 2, 1600, 3200, 3200)`, f.wholesale.ID, f.variant.ID)
	require.NoError(t, err)
	f.labelURL = "https://labels.example/" + tag + "/label.pdf"
	_, err = tx.Exec(ctx, `INSERT INTO shipments (order_id, provider, tracking_number, label_url, carrier_name, service_name,
		label_cost_cents, label_currency, weight_oz, length_in, width_in, height_in, created_by)
		VALUES ($1, 'shippo', '9400TEST', $2, 'USPS', 'Ground Advantage', 512, 'USD', 24, 8, 6, 4, $3)`,
		f.wholesale.ID, f.labelURL, staff.ID)
	require.NoError(t, err)

	f.retail = testutil.CreateOrder(t, tx, f.customer.ID, addr.ID, addr.ID,
		testutil.WithOrderChannel(domain.OrderChannelRetail),
		testutil.WithOrderStatus(domain.OrderStatusProcessing),
		testutil.WithPaymentStatus(domain.PaymentStatusCaptured))
	require.NoError(t, tx.Commit(ctx))

	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, `DELETE FROM orders WHERE customer_id = $1`, f.customer.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM addresses WHERE customer_id = $1`, f.customer.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM customers WHERE id = $1`, f.customer.ID)
	})
	return f
}

// orders.list narrows by channel and names each order's customer as the
// admin does: a wholesale account by its company.
func TestAPIOrdersList_ChannelAndCustomerName(t *testing.T) {
	d := newAPITestDeps()
	f := commitShopFixture(t)

	var got api.List[api.OrderSummary]
	decodeAPI(t, agentRead(t, d, "/api/v1/orders?channel=wholesale&customer_id="+f.customer.ID.String()), &got)
	require.Len(t, got.Items, 1)
	assert.Equal(t, 1, got.Total)
	assert.Equal(t, f.wholesale.ID.String(), got.Items[0].ID)
	assert.Equal(t, "wholesale", got.Items[0].Channel)
	assert.Equal(t, "invoiced", got.Items[0].PaymentStatus)
	assert.Equal(t, "local_delivery", got.Items[0].ShippingMethod)
	assert.True(t, strings.HasPrefix(got.Items[0].CustomerName, "Diner "), got.Items[0].CustomerName)

	decodeAPI(t, agentRead(t, d, "/api/v1/orders?channel=retail&customer_id="+f.customer.ID.String()), &got)
	require.Len(t, got.Items, 1)
	assert.Equal(t, f.retail.ID.String(), got.Items[0].ID)
}

// orders.get is the order as the order page shows it: lines named, the
// customer's terms, and the QuickBooks invoice with the day it falls due.
// Never a shipping label's URL.
func TestAPIOrdersGet(t *testing.T) {
	d := newAPITestDeps()
	denver, err := time.LoadLocation("America/Denver")
	require.NoError(t, err)
	d.MerchantTZ = denver
	f := commitShopFixture(t)

	w := agentRead(t, d, "/api/v1/orders/"+f.wholesale.ID.String())
	var got api.Order
	decodeAPI(t, w, &got)
	require.Len(t, got.LineItems, 1)
	assert.Equal(t, f.product.Title, got.LineItems[0].ProductTitle)
	assert.Equal(t, f.variant.SKU, got.LineItems[0].SKU)
	assert.Equal(t, 2, got.LineItems[0].Quantity)

	require.NotNil(t, got.Customer)
	assert.Equal(t, "wholesale", got.Customer.AccountType)
	require.NotNil(t, got.Customer.PaymentTermsDays)
	assert.Equal(t, 7, *got.Customer.PaymentTermsDays)

	require.NotNil(t, got.Invoice, "an invoiced wholesale order carries its invoice")
	require.NotNil(t, got.Invoice.Number)
	assert.Equal(t, "INV-1042", *got.Invoice.Number)
	require.NotNil(t, got.Invoice.DueDate)
	assert.Equal(t, "2026-11-09", *got.Invoice.DueDate, "placed 2 Nov in Denver, on NET 7")
	require.NotNil(t, got.ScheduledDeliveryDate)
	assert.Equal(t, "2026-11-05", *got.ScheduledDeliveryDate, "a date column is its day, never zone-shifted")

	require.Len(t, got.Shipments, 1)
	assert.Equal(t, "9400TEST", got.Shipments[0].TrackingNumber)
	assert.NotContains(t, w.Body.String(), f.labelURL)
	assert.NotContains(t, strings.ToLower(w.Body.String()), "label_url")

	var retail api.Order
	decodeAPI(t, agentRead(t, d, "/api/v1/orders/"+f.retail.ID.String()), &retail)
	assert.Nil(t, retail.Invoice, "a retail order paid by card has no invoice")

	// Waiting on QuickBooks: no invoice yet, but on terms, so the due date
	// is known.
	_, err = testPool.Exec(context.Background(), `UPDATE orders SET qb_invoice_id = NULL, qb_invoice_no = NULL,
		payment_status = 'pending_invoice' WHERE id = $1`, f.wholesale.ID)
	require.NoError(t, err)
	var pending api.Order
	decodeAPI(t, agentRead(t, d, "/api/v1/orders/"+f.wholesale.ID.String()), &pending)
	require.NotNil(t, pending.Invoice)
	assert.Nil(t, pending.Invoice.Number)
	require.NotNil(t, pending.Invoice.DueDate)

	// A retail order in an invoice state (never, in practice) still has no
	// due date: terms are wholesale's.
	_, err = testPool.Exec(context.Background(), `UPDATE orders SET payment_status = 'invoiced' WHERE id = $1`, f.retail.ID)
	require.NoError(t, err)
	decodeAPI(t, agentRead(t, d, "/api/v1/orders/"+f.retail.ID.String()), &retail)
	assert.Nil(t, retail.Invoice)
}

// fulfillment.queue is the admin's queue: the wholesale order waits in
// needs_action, and is not in shipped.
func TestAPIFulfillmentQueue(t *testing.T) {
	d := newAPITestDeps()
	f := commitShopFixture(t)

	has := func(q api.FulfillmentQueue) bool {
		for _, o := range q.Items {
			if o.ID == f.wholesale.ID.String() {
				return true
			}
		}
		return false
	}
	var q api.FulfillmentQueue
	decodeAPI(t, agentRead(t, d, "/api/v1/fulfillment?channel=wholesale&limit=200"), &q)
	assert.Equal(t, "needs_action", q.View, "the default view")
	assert.True(t, has(q), "an unfulfilled order needs action")
	assert.GreaterOrEqual(t, q.Counts.NeedsAction, 1)

	decodeAPI(t, agentRead(t, d, "/api/v1/fulfillment?channel=wholesale&view=shipped&limit=200"), &q)
	assert.False(t, has(q))
}

// fulfillment.load_list is every delivery order waiting and the pounds of
// each coffee to load: two 340 g bags is 680 g, 1.5 lb.
func TestAPILoadList(t *testing.T) {
	d := newAPITestDeps()
	f := commitShopFixture(t)

	var got api.LoadList
	decodeAPI(t, agentRead(t, d, "/api/v1/fulfillment/load-list"), &got)
	found := false
	for _, o := range got.Orders {
		found = found || o.ID == f.wholesale.ID.String()
	}
	assert.True(t, found, "the delivery order is on the load list")
	var line *api.LoadLine
	for i := range got.Lines {
		if got.Lines[i].ProductID == f.product.ID.String() {
			line = &got.Lines[i]
		}
	}
	require.NotNil(t, line)
	assert.Equal(t, 2, line.Units)
	assert.Equal(t, 680, line.WeightGrams)
	assert.Equal(t, 1.5, line.Pounds)
}

// products.get is a product with its variants' SKUs, weights and base prices.
func TestAPIProductsGet(t *testing.T) {
	d := newAPITestDeps()
	f := commitShopFixture(t)

	var got api.Product
	decodeAPI(t, agentRead(t, d, "/api/v1/products/"+f.product.ID.String()), &got)
	assert.Equal(t, f.product.Title, got.Title)
	require.Len(t, got.Variants, 1)
	assert.Equal(t, f.variant.SKU, got.Variants[0].SKU)
	require.NotNil(t, got.Variants[0].WeightGrams)
	assert.Equal(t, 340, *got.Variants[0].WeightGrams)
	require.NotNil(t, got.Variants[0].PriceCents)
	assert.Equal(t, 1600, *got.Variants[0].PriceCents)
	assert.Equal(t, "USD", got.Currency)
}

// audit.list never hands out an entry's snapshot, and replaces any metadata
// field named like a secret.
func TestAPIAuditList_NoSnapshotAndRedacted(t *testing.T) {
	d := newAPITestDeps()
	ctx := context.Background()
	resource := uuid.New()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, audit.NewAuditWriter().Record(ctx, tx, audit.AuditEntry{
		ActorType: domain.AuditActorTypeSystem, ActorName: "test", Action: "shipment.label_created",
		ResourceType: "shipment", ResourceID: resource,
		After:    map[string]any{"label_url": "https://labels.example/snapshot.pdf"},
		Metadata: map[string]any{"label_url": "https://labels.example/meta.pdf", "refresh_token": "rt-1", "order": "1042"},
	}))
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM audit_log WHERE resource_id = $1`, resource)
	})

	w := agentRead(t, d, "/api/v1/audit?resource_id="+resource.String())
	var got api.List[api.AuditEntry]
	decodeAPI(t, w, &got)
	require.Len(t, got.Items, 1)
	assert.Equal(t, "shipment.label_created", got.Items[0].Action)
	assert.Equal(t, "1042", got.Items[0].Metadata["order"])
	assert.Equal(t, redactedValue, got.Items[0].Metadata["label_url"])
	assert.Equal(t, redactedValue, got.Items[0].Metadata["refresh_token"])
	assert.NotContains(t, w.Body.String(), "labels.example")
	assert.NotContains(t, w.Body.String(), "snapshot")
}

// Dismissing a failed sign-in email job records its arguments in the audit
// log as one raw-JSON string, the customer's sign-in token inside. audit.list
// hands that string out with the token replaced.
func TestAPIAuditList_DismissedJobArgsAreRedacted(t *testing.T) {
	d := newAPITestDeps()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, audit.NewAuditWriter().Record(ctx, tx, audit.AuditEntry{
		ActorType: domain.AuditActorTypeSystem, ActorName: "test", Action: audit.AuditJobDismissed,
		ResourceType: "river_job", ResourceID: uuid.Nil,
		Metadata: map[string]any{
			"job_id": 99, "kind": "magic_link_send",
			"args": `{"customer_id":"c1","raw_token":"SECRET-SIGNIN-TOKEN"}`,
		},
	}))
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM audit_log WHERE metadata->>'kind' = 'magic_link_send' AND metadata->>'job_id' = '99'`)
	})

	w := agentRead(t, d, "/api/v1/audit?action="+audit.AuditJobDismissed+"&limit=200")
	assert.NotContains(t, w.Body.String(), "SECRET-SIGNIN-TOKEN")
	var got api.List[api.AuditEntry]
	decodeAPI(t, w, &got)
	found := false
	for _, e := range got.Items {
		if e.Metadata["kind"] == "magic_link_send" {
			found = true
			args, _ := e.Metadata["args"].(string)
			assert.Contains(t, args, `"customer_id":"c1"`)
			assert.Contains(t, args, `"raw_token":"`+redactedValue+`"`)
		}
	}
	assert.True(t, found)
}

// Every name a secret goes by is replaced, in any case or spelling of its
// separators. Listed here, not read from secretKeys, so dropping one fails.
func TestRedact_EverySecretName(t *testing.T) {
	for _, k := range []string{
		"token", "raw_token", "rawToken", "secret", "client_secret", "api_key", "API-Key",
		"password", "password_hash", "secret_hash", "code", "label_url", "access_token",
		"refresh_token", "client_id", "realm", "realm_id", "coupon_code", "coupon_codes",
	} {
		got := redactMap(map[string]any{k: "x", "keep": "y"})
		assert.Equal(t, redactedValue, got[k], k)
		assert.Equal(t, "y", got["keep"], k)
	}
	assert.Equal(t, "a note", redactSecrets("a note"), "a plain string is left alone")
	assert.Equal(t, redactedValue, redactSecrets(`{"raw_token": "x"`), "JSON-looking but broken is withheld")
}

// A failed job's arguments are handed out with any field named like a
// secret replaced, however deep, and JSON that does not parse not at all.
func TestRedactJSON(t *testing.T) {
	got := redactJSON([]byte(`{"order_id":"o1","realm_id":"9341","nested":{"accessToken":"a","items":[{"Label-URL":"u","sku":"RR"}]}}`))
	var v map[string]any
	require.NoError(t, json.Unmarshal(got, &v))
	assert.Equal(t, "o1", v["order_id"])
	assert.Equal(t, redactedValue, v["realm_id"])
	nested := v["nested"].(map[string]any)
	assert.Equal(t, redactedValue, nested["accessToken"])
	item := nested["items"].([]any)[0].(map[string]any)
	assert.Equal(t, redactedValue, item["Label-URL"])
	assert.Equal(t, "RR", item["sku"])
	assert.Equal(t, "null", string(redactJSON([]byte(`{not json`))))
}
