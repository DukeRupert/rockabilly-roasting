package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// The API's order writes, as the shop's agent sends them. The data is
// committed: each request opens its own transaction.

// newWriteTestDeps is the API's deps with the idempotency store and an
// OrderService that queues its customer emails through River, as the server
// wires it.
func newWriteTestDeps(t *testing.T) *Deps {
	t.Helper()
	d := newAPITestDeps()
	withRiver(t, d)
	d.APIIdempotency = app.NewAPIIdempotencyService(store.NewAPIIdempotencyStore())
	d.OrderService = app.NewOrderService(store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry()).
		WithEnqueuer(jobs.NewEnqueuer(d.RiverClient)).
		WithShipments(store.NewShippingStore())
	return d
}

// writer is an agent account and its token, holding every order scope.
type writer struct {
	d       *Deps
	router  http.Handler
	staffID uuid.UUID
	tokenID uuid.UUID
	raw     string
}

func newWriter(t *testing.T, d *Deps, perms ...string) writer {
	t.Helper()
	if len(perms) == 0 {
		perms = []string{auth.PermViewOrders, auth.PermUpdateFulfillment}
	}
	staff := commitStaff(t, domain.StaffRoleAgent)
	tok, raw := scopedToken(t, d, staff, perms...)
	return writer{d: d, router: NewRouter(d), staffID: staff.ID, tokenID: tok.ID, raw: raw}
}

// post sends a write with key as its Idempotency-Key ("" for none).
func (wr writer) post(path, key, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = apiRequest(http.MethodPost, path, wr.raw)
	} else {
		r = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+wr.raw)
		r.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		r.Header.Set(api.IdempotencyKeyHeader, key)
	}
	w := httptest.NewRecorder()
	wr.router.ServeHTTP(w, r)
	return w
}

func (wr writer) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	wr.router.ServeHTTP(w, apiRequest(http.MethodGet, path, wr.raw))
	return w
}

func orderChange(t *testing.T, w *httptest.ResponseRecorder) api.WriteResult[api.OrderChange] {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var got api.WriteResult[api.OrderChange]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got), w.Body.String())
	return got
}

// orderOf commits an order for a fresh customer.
func orderOf(t *testing.T, method domain.ShippingMethod) *domain.Order {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	c := testutil.CreateCustomer(t, tx)
	a := testutil.CreateAddress(t, tx, c.ID)
	o := testutil.CreateOrder(t, tx, c.ID, a.ID, a.ID,
		testutil.WithOrderStatus(domain.OrderStatusConfirmed),
		testutil.WithPaymentStatus(domain.PaymentStatusCaptured),
		testutil.WithFulfillmentStatus(domain.FulfillmentStatusUnfulfilled),
		testutil.WithShippingMethod(method))
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, `DELETE FROM river_job WHERE args->>'order_id' = $1`, o.ID.String())
		_, _ = testPool.Exec(ctx, `DELETE FROM orders WHERE id = $1`, o.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM addresses WHERE customer_id = $1`, c.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM customers WHERE id = $1`, c.ID)
	})
	return o
}

func fulfillmentOf(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var s string
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT fulfillment_status FROM orders WHERE id = $1`, id).Scan(&s))
	return s
}

func emailJobs(t *testing.T, kind string, orderID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM river_job WHERE kind = $1 AND args->>'order_id' = $2`, kind, orderID.String()).Scan(&n))
	return n
}

func auditRows(t *testing.T, action string, orderID uuid.UUID) []map[string]any {
	t.Helper()
	rows, err := testPool.Query(context.Background(),
		`SELECT actor_id, metadata FROM audit_log WHERE action = $1 AND resource_id = $2`, action, orderID)
	require.NoError(t, err)
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var actor *uuid.UUID
		var meta map[string]any
		require.NoError(t, rows.Scan(&actor, &meta))
		if actor != nil {
			meta["_actor_id"] = actor.String()
		}
		out = append(out, meta)
	}
	return out
}

// orders.fulfill moves the order, answers with it, and leaves an audit row
// under the agent's name that says which token made the change.
func TestAPIWrite_FulfillIsAuditedAsTheToken(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodShipped)

	got := orderChange(t, wr.post("/api/v1/orders/"+o.ID.String()+"/fulfill", "fulfill-1", ""))
	assert.False(t, got.DryRun)
	assert.Equal(t, "fulfilled", got.Result.Order.FulfillmentStatus)
	assert.Equal(t, "fulfilled", fulfillmentOf(t, o.ID))

	rows := auditRows(t, audit.AuditOrderFulfilled, o.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, wr.staffID.String(), rows[0]["_actor_id"])
	assert.Equal(t, fmt.Sprintf("token:%s", wr.tokenID), rows[0]["via"])
}

// A dry run answers with the order as it would be and keeps nothing: not
// the change, not the audit row, and not the customer's email.
func TestAPIWrite_DryRunSendsNoEmail(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodPickup)
	path := "/api/v1/orders/" + o.ID.String() + "/ready-for-pickup"

	got := orderChange(t, wr.post(path+"?dry_run=1", "ready-dry", ""))
	assert.True(t, got.DryRun)
	assert.Equal(t, "ready_for_pickup", got.Result.Order.FulfillmentStatus)
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, o.ID))
	assert.Zero(t, emailJobs(t, "email:order_ready_for_pickup", o.ID))
	assert.Empty(t, auditRows(t, audit.AuditOrderReadyForPickup, o.ID))

	// The same key again, for real: a dry run kept nothing to replay.
	got = orderChange(t, wr.post(path, "ready-dry", ""))
	assert.False(t, got.DryRun)
	assert.Equal(t, "ready_for_pickup", fulfillmentOf(t, o.ID))
	assert.Equal(t, 1, emailJobs(t, "email:order_ready_for_pickup", o.ID), "the real write queues the email")
}

// Out for delivery emails the customer; orders.revert_shipment undoes the
// step but cannot unsend the email.
func TestAPIWrite_OutForDeliveryAndRevert(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodLocalDelivery)
	base := "/api/v1/orders/" + o.ID.String()

	orderChange(t, wr.post(base+"/out-for-delivery", "ofd-1", ""))
	assert.Equal(t, "shipped", fulfillmentOf(t, o.ID))
	assert.Equal(t, 1, emailJobs(t, "email:order_out_for_delivery", o.ID))

	orderChange(t, wr.post(base+"/revert-shipment", "ofd-revert-1", ""))
	assert.Equal(t, "fulfilled", fulfillmentOf(t, o.ID))
	assert.Equal(t, 1, emailJobs(t, "email:order_out_for_delivery", o.ID), "the email stays queued")
}

// A retry with the same key is answered from the first answer and writes
// once; the same key on a different request is refused.
func TestAPIWrite_IdempotencyKey(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodShipped)
	path := "/api/v1/orders/" + o.ID.String() + "/fulfill"

	first := wr.post(path, "same-key", "")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	again := wr.post(path, "same-key", "")
	require.Equal(t, http.StatusOK, again.Code, "a retry is not refused as already fulfilled")
	assert.Equal(t, "true", again.Header().Get(api.ReplayedHeader))
	assert.JSONEq(t, first.Body.String(), again.Body.String())
	assert.Len(t, auditRows(t, audit.AuditOrderFulfilled, o.ID), 1, "written once")

	other := orderOf(t, domain.ShippingMethodShipped)
	apiErrorBody(t, wr.post("/api/v1/orders/"+other.ID.String()+"/fulfill", "same-key", ""), http.StatusConflict)
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, other.ID))

	// Another token's key is its own.
	wr2 := newWriter(t, d)
	orderChange(t, wr2.post("/api/v1/orders/"+other.ID.String()+"/fulfill", "same-key", ""))
}

// What a write refuses before it runs: no key, a body where none is taken,
// a field the body does not have, a body that is not JSON.
func TestAPIWrite_RefusesBadRequests(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodShipped)
	base := "/api/v1/orders/" + o.ID.String()

	apiErrorBody(t, wr.post(base+"/fulfill", "", ""), http.StatusBadRequest)
	apiErrorBody(t, wr.post(base+"/fulfill", "has space", ""), http.StatusBadRequest)
	apiErrorBody(t, wr.post(base+"/fulfill", "k1", `{"x":1}`), http.StatusBadRequest)
	apiErrorBody(t, wr.post(base+"/note", "k2", `{"internal_note":"hi","extra":1}`), http.StatusBadRequest)
	apiErrorBody(t, wr.post(base+"/note", "k3", `{"internal_note":"hi"} {}`), http.StatusBadRequest)

	r := httptest.NewRequest(http.MethodPost, base+"/note", strings.NewReader(`internal_note=hi`))
	r.Header.Set("Authorization", "Bearer "+wr.raw)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set(api.IdempotencyKeyHeader, "k4")
	w := httptest.NewRecorder()
	wr.router.ServeHTTP(w, r)
	apiErrorBody(t, w, http.StatusUnsupportedMediaType)

	assert.Equal(t, "unfulfilled", fulfillmentOf(t, o.ID), "nothing refused was written")
	apiErrorBody(t, wr.post("/api/v1/orders/"+uuid.NewString()+"/fulfill", "k5", ""), http.StatusNotFound)
}

// orders.note takes only orders:view, as the admin's note does; a token
// without orders:fulfill can write the note but not move the order.
func TestAPIWrite_NoteNeedsOnlyView(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d, auth.PermViewOrders)
	o := orderOf(t, domain.ShippingMethodShipped)
	base := "/api/v1/orders/" + o.ID.String()

	got := orderChange(t, wr.post(base+"/note", "note-1", `{"internal_note":"Call before 10"}`))
	require.NotNil(t, got.Result.Order.InternalNote)
	assert.Equal(t, "Call before 10", *got.Result.Order.InternalNote)
	apiErrorBody(t, wr.post(base+"/fulfill", "note-2", ""), http.StatusForbidden)
}

// A dealer's choice order: fulfilling is refused until its picks are saved,
// which the agent reads, saves, then fulfills.
func TestAPIWrite_DealersChoicePicks(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	ctx := context.Background()

	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	tag := uuid.NewString()[:8]
	var coffees []uuid.UUID
	for _, title := range []string{"Cloud 9", "Rebel Blend", "Hot Rod"} {
		p := testutil.CreateProduct(t, tx, testutil.WithProductTitle(title+" "+tag), testutil.WithProductSlug(strings.ToLower(strings.ReplaceAll(title, " ", "-"))+"-"+tag),
			testutil.WithProductStatus(domain.ProductStatusActive), testutil.WithProductVisibility(domain.ProductVisibilityPublic))
		v := testutil.CreateVariant(t, tx, p.ID)
		tagTwelveOunce(t, tx, p.ID, v.ID)
		coffees = append(coffees, p.ID)
	}
	pack := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Dealer's Choice "+tag), testutil.WithProductSlug("dc-"+tag),
		testutil.WithProductStatus(domain.ProductStatusActive), testutil.WithProductVisibility(domain.ProductVisibilityPublic))
	packVariant := testutil.CreateVariant(t, tx, pack.ID)
	require.NoError(t, d.DealersChoiceService.SetPickRule(ctx, tx, pack.ID, packVariant.ID, 2, false, testutil.TestActor()))
	c := testutil.CreateCustomer(t, tx)
	a := testutil.CreateAddress(t, tx, c.ID)
	o := testutil.CreateOrder(t, tx, c.ID, a.ID, a.ID,
		testutil.WithOrderStatus(domain.OrderStatusConfirmed), testutil.WithPaymentStatus(domain.PaymentStatusCaptured),
		testutil.WithFulfillmentStatus(domain.FulfillmentStatusUnfulfilled), testutil.WithShippingMethod(domain.ShippingMethodShipped))
	var lineID uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO line_items (order_id, variant_id, quantity, unit_price, subtotal, total)
		VALUES ($1, $2, 1, 4500, 4500, 4500) RETURNING id`, o.ID, packVariant.ID).Scan(&lineID))
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, `DELETE FROM orders WHERE id = $1`, o.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM addresses WHERE customer_id = $1`, c.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM customers WHERE id = $1`, c.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM products WHERE id = ANY($1)`, append(coffees, pack.ID))
	})
	base := "/api/v1/orders/" + o.ID.String()

	apiErrorBody(t, wr.post(base+"/fulfill", "dc-fulfill-early", ""), http.StatusUnprocessableEntity)

	var plan api.OrderPicks
	decodeAPI(t, wr.get(base+"/picks"), &plan)
	require.Len(t, plan.Lines, 1)
	line := plan.Lines[0]
	assert.Equal(t, lineID.String(), line.LineItemID)
	assert.Equal(t, 2, line.Required)
	assert.False(t, line.Confirmed)
	offered := map[string]bool{}
	for _, opt := range line.Options {
		offered[opt.ProductID] = true
	}
	for _, id := range coffees {
		assert.True(t, offered[id.String()], "every coffee in the pool is offered")
	}

	picksPath := base + "/line-items/" + lineID.String() + "/picks"
	apiErrorBody(t, wr.post(picksPath, "dc-short", `{"product_ids":["`+coffees[0].String()+`"]}`), http.StatusUnprocessableEntity)
	apiErrorBody(t, wr.post(picksPath, "dc-junk", `{"product_ids":["nope","`+coffees[0].String()+`"]}`), http.StatusBadRequest)

	w := wr.post(picksPath, "dc-save", `{"product_ids":["`+coffees[0].String()+`","`+coffees[2].String()+`"]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var saved api.WriteResult[api.OrderPicks]
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))
	require.Len(t, saved.Result.Lines, 1)
	assert.True(t, saved.Result.Lines[0].Confirmed)
	assert.Equal(t, []string{coffees[0].String(), coffees[2].String()}, saved.Result.Lines[0].Selected)

	orderChange(t, wr.post(base+"/fulfill", "dc-fulfill", ""))
	assert.Equal(t, "fulfilled", fulfillmentOf(t, o.ID))
}

// tagTwelveOunce gives a variant a Size of "12 oz": the dealer's choice pool
// is the 12 oz bags.
func tagTwelveOunce(t *testing.T, tx pgx.Tx, productID, variantID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	var optID, valID uuid.UUID
	require.NoError(t, tx.QueryRow(ctx,
		`INSERT INTO product_options (product_id, name) VALUES ($1, 'Size') RETURNING id`, productID).Scan(&optID))
	require.NoError(t, tx.QueryRow(ctx,
		`INSERT INTO product_option_values (product_option_id, value) VALUES ($1, '12 oz') RETURNING id`, optID).Scan(&valID))
	_, err := tx.Exec(ctx,
		`INSERT INTO variant_option_values (variant_id, product_option_value_id) VALUES ($1, $2)`, variantID, valID)
	require.NoError(t, err)
}

// Each step goes to its own service: fulfill, undo it, fulfill again and
// ship; and a pickup order made ready, then collected. Shipping an order
// with no label queues no shipped email: there is no tracking number to
// send.
func TestAPIWrite_EveryStepIsItsOwn(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)

	shipped := orderOf(t, domain.ShippingMethodShipped)
	base := "/api/v1/orders/" + shipped.ID.String()
	orderChange(t, wr.post(base+"/fulfill", "step-1", ""))
	assert.Equal(t, "fulfilled", fulfillmentOf(t, shipped.ID))
	orderChange(t, wr.post(base+"/revert-fulfillment", "step-2", ""))
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, shipped.ID))
	orderChange(t, wr.post(base+"/fulfill", "step-3", ""))
	got := orderChange(t, wr.post(base+"/ship", "step-4", ""))
	assert.Equal(t, "shipped", got.Result.Order.FulfillmentStatus)
	assert.Equal(t, "shipped", fulfillmentOf(t, shipped.ID))
	assert.Zero(t, emailJobs(t, "email:order_shipped", shipped.ID), "no label, no tracking email")

	pickup := orderOf(t, domain.ShippingMethodPickup)
	base = "/api/v1/orders/" + pickup.ID.String()
	apiErrorBody(t, wr.post(base+"/picked-up", "step-5", ""), http.StatusConflict)
	orderChange(t, wr.post(base+"/ready-for-pickup", "step-6", ""))
	orderChange(t, wr.post(base+"/picked-up", "step-7", ""))
	assert.Equal(t, "delivered", fulfillmentOf(t, pickup.ID))
}
