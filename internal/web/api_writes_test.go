package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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

// orderOf commits a paid, open, unfulfilled order for a fresh customer.
func orderOf(t *testing.T, method domain.ShippingMethod) *domain.Order {
	t.Helper()
	return orderWith(t, testutil.WithShippingMethod(method))
}

// orderWith commits an order for a fresh customer: paid, open and
// unfulfilled, unless opts say otherwise.
func orderWith(t *testing.T, opts ...testutil.OrderOption) *domain.Order {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	c := testutil.CreateCustomer(t, tx)
	a := testutil.CreateAddress(t, tx, c.ID)
	o := testutil.CreateOrder(t, tx, c.ID, a.ID, a.ID, append([]testutil.OrderOption{
		testutil.WithOrderStatus(domain.OrderStatusConfirmed),
		testutil.WithPaymentStatus(domain.PaymentStatusCaptured),
		testutil.WithFulfillmentStatus(domain.FulfillmentStatusUnfulfilled),
		testutil.WithShippingMethod(domain.ShippingMethodShipped),
	}, opts...)...)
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

// Every step the admin would not offer is refused, and refused before it
// queues an email: a cancelled or refunded order, an unpaid order to
// fulfill, a pickup order to ship.
func TestAPIWrite_RefusesWhatTheAdminDoesNotOffer(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	cancelled := testutil.WithOrderStatus(domain.OrderStatusCancelled)
	refunded := testutil.WithOrderStatus(domain.OrderStatusRefunded)
	pickup := testutil.WithShippingMethod(domain.ShippingMethodPickup)
	local := testutil.WithShippingMethod(domain.ShippingMethodLocalDelivery)
	fulfilled := testutil.WithFulfillmentStatus(domain.FulfillmentStatusFulfilled)

	for _, c := range []struct {
		name, step, email string
		opts              []testutil.OrderOption
	}{
		{"cancelled pickup made ready", "ready-for-pickup", "email:order_ready_for_pickup", []testutil.OrderOption{cancelled, pickup}},
		{"cancelled delivery sent out", "out-for-delivery", "email:order_out_for_delivery", []testutil.OrderOption{cancelled, local}},
		{"refunded pickup made ready", "ready-for-pickup", "email:order_ready_for_pickup", []testutil.OrderOption{refunded, pickup, fulfilled}},
		{"cancelled order fulfilled", "fulfill", "", []testutil.OrderOption{cancelled}},
		{"failed payment fulfilled", "fulfill", "", []testutil.OrderOption{testutil.WithPaymentStatus(domain.PaymentStatusFailed)}},
		{"wholesale on terms fulfilled", "fulfill", "", []testutil.OrderOption{testutil.WithPaymentStatus(domain.PaymentStatusPendingInvoice)}},
		{"pickup order shipped", "ship", "email:order_shipped", []testutil.OrderOption{pickup, fulfilled}},
		{"delivery order shipped", "ship", "email:order_shipped", []testutil.OrderOption{local, fulfilled}},
		{"refunded order unfulfilled", "revert-fulfillment", "", []testutil.OrderOption{refunded, fulfilled}},
		{"refunded order unshipped", "revert-shipment", "", []testutil.OrderOption{refunded, testutil.WithFulfillmentStatus(domain.FulfillmentStatusShipped)}},
		{"cancelled order collected", "picked-up", "", []testutil.OrderOption{cancelled, pickup, testutil.WithFulfillmentStatus(domain.FulfillmentStatusReadyForPickup)}},
	} {
		o := orderWith(t, c.opts...)
		before := fulfillmentOf(t, o.ID)
		apiErrorBody(t, wr.post("/api/v1/orders/"+o.ID.String()+"/"+c.step, "refuse-"+o.ID.String(), ""), http.StatusConflict)
		assert.Equal(t, before, fulfillmentOf(t, o.ID), c.name)
		if c.email != "" {
			assert.Zero(t, emailJobs(t, c.email, o.ID), c.name)
		}
	}
}

// orders.note replaces the note, so a body without internal_note is refused
// rather than read as "clear it".
func TestAPIWrite_NoteNeedsTheField(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodShipped)
	base := "/api/v1/orders/" + o.ID.String() + "/note"

	orderChange(t, wr.post(base, "n-1", `{"internal_note":"Gate code 4411"}`))
	apiErrorBody(t, wr.post(base, "n-2", `{}`), http.StatusBadRequest)
	apiErrorBody(t, wr.post(base, "n-3", ""), http.StatusBadRequest)
	var note *string
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT internal_note FROM orders WHERE id = $1`, o.ID).Scan(&note))
	require.NotNil(t, note)
	assert.Equal(t, "Gate code 4411", *note)
	got := orderChange(t, wr.post(base, "n-4", `{"internal_note":""}`))
	assert.True(t, got.Result.Order.InternalNote == nil || *got.Result.Order.InternalNote == "", "\"\" clears it")
}

// Each write route asks for the admin's permission for the same button
// (#101): the note is orders:view, every step orders:fulfill. Listed here,
// not read from the table, so a route's permission cannot drift unseen.
var orderWritePerms = map[string]string{
	"orders.fulfill":            auth.PermUpdateFulfillment,
	"orders.ship":               auth.PermUpdateFulfillment,
	"orders.ready_for_pickup":   auth.PermUpdateFulfillment,
	"orders.picked_up":          auth.PermUpdateFulfillment,
	"orders.out_for_delivery":   auth.PermUpdateFulfillment,
	"orders.revert_fulfillment": auth.PermUpdateFulfillment,
	"orders.revert_shipment":    auth.PermUpdateFulfillment,
	"orders.save_picks":         auth.PermUpdateFulfillment,
	"orders.note":               auth.PermViewOrders,
	"orders.mark_paid":          auth.PermSyncInvoices,
}

// A token holding only orders:view is refused every write that needs more,
// and nothing else; and every order write is in the list above.
func TestAPIWrite_EveryRoutesPermission(t *testing.T) {
	d := newWriteTestDeps(t)
	viewer := newWriter(t, d, auth.PermViewOrders)
	seen := 0
	for _, rt := range api.Routes {
		if !rt.Write || !strings.HasPrefix(rt.Name, "orders.") {
			continue
		}
		want, ok := orderWritePerms[rt.Name]
		require.True(t, ok, "%s is not in orderWritePerms", rt.Name)
		seen++
		path := strings.NewReplacer("{id}", uuid.NewString(), "{line_item_id}", uuid.NewString()).Replace(rt.Path)
		w := viewer.post(path, "perm-"+rt.Name, "")
		if want != auth.PermViewOrders {
			apiErrorBody(t, w, http.StatusForbidden)
		} else {
			assert.NotEqual(t, http.StatusForbidden, w.Code, rt.Name)
		}
	}
	assert.Equal(t, len(orderWritePerms), seen, "every listed route exists")
}

// The body is part of what a key promises: the same key with another body
// is refused, and a key past 255 characters is refused outright.
func TestAPIWrite_KeyCoversTheBody(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodShipped)
	base := "/api/v1/orders/" + o.ID.String() + "/note"

	orderChange(t, wr.post(base, "body-key", `{"internal_note":"first"}`))
	apiErrorBody(t, wr.post(base, "body-key", `{"internal_note":"second"}`), http.StatusConflict)
	apiErrorBody(t, wr.post(base, strings.Repeat("k", api.MaxIdempotencyKeyLen+1), `{"internal_note":"x"}`), http.StatusBadRequest)
	orderChange(t, wr.post(base, strings.Repeat("k", api.MaxIdempotencyKeyLen), `{"internal_note":"x"}`))
}

// Retries sent at once with one key write once and all succeed: the ones
// that lose the race are answered with the winner's answer.
func TestAPIWrite_ConcurrentRetriesWriteOnce(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	// Several rounds: one may serialize by chance, not all of them.
	for round := range 6 {
		o := orderOf(t, domain.ShippingMethodShipped)
		path := "/api/v1/orders/" + o.ID.String() + "/fulfill"
		key := fmt.Sprintf("race-key-%d", round)

		const n = 8
		codes := make(chan int, n)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				codes <- wr.post(path, key, "").Code
			}()
		}
		close(start)
		wg.Wait()
		close(codes)
		for code := range codes {
			assert.Equal(t, http.StatusOK, code, "round %d", round)
		}
		assert.Len(t, auditRows(t, audit.AuditOrderFulfilled, o.ID), 1, "round %d", round)
	}
}

// Claim locks the key for the claiming transaction: a second claim on it
// waits until the first commits, then gets the first one's answer rather
// than running the write again.
func TestAPIIdempotency_ClaimWaitsForTheKey(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	svc := d.APIIdempotency
	ctx := context.Background()

	first, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer first.Rollback(ctx) //nolint:errcheck
	kept, err := svc.Claim(ctx, first, wr.tokenID, "claim-key", "orders.fulfill", "h1")
	require.NoError(t, err)
	require.Nil(t, kept, "a new key")

	type claim struct {
		kept *app.IdempotentAnswer
		err  error
	}
	second := make(chan claim, 1)
	go func() {
		tx, err := testPool.Begin(ctx)
		if err != nil {
			second <- claim{err: err}
			return
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		k, err := svc.Claim(ctx, tx, wr.tokenID, "claim-key", "orders.fulfill", "h1")
		second <- claim{k, err}
	}()

	select {
	case <-second:
		t.Fatal("the second claim did not wait for the first transaction")
	case <-time.After(300 * time.Millisecond):
	}

	require.NoError(t, svc.Record(ctx, first, wr.tokenID, "claim-key", "orders.fulfill", "h1", http.StatusOK, []byte(`{"dry_run":false}`)))
	require.NoError(t, first.Commit(ctx))

	select {
	case got := <-second:
		require.NoError(t, got.err)
		require.NotNil(t, got.kept, "the second claim is answered from the first")
		assert.JSONEq(t, `{"dry_run":false}`, string(got.kept.Body))
	case <-time.After(5 * time.Second):
		t.Fatal("the second claim never returned")
	}
}

// The write path claims its key before it runs: a write whose key another
// transaction holds waits, and is then answered from what that one kept,
// without running. Here the holder is the test, and what it keeps is not
// what fulfilling would answer, so a write that ran anyway shows.
func TestAPIWrite_WaitsForItsKey(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodShipped)
	path := "/api/v1/orders/" + o.ID.String() + "/fulfill"
	hash := sha256.Sum256([]byte("orders.fulfill\n" + path + "\n"))
	ctx := context.Background()

	holder, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer holder.Rollback(ctx) //nolint:errcheck
	_, err = d.APIIdempotency.Claim(ctx, holder, wr.tokenID, "held-key", "orders.fulfill", hex.EncodeToString(hash[:]))
	require.NoError(t, err)

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- wr.post(path, "held-key", "") }()
	select {
	case <-answered:
		t.Fatal("the write did not wait for its key")
	case <-time.After(300 * time.Millisecond):
	}

	require.NoError(t, d.APIIdempotency.Record(ctx, holder, wr.tokenID, "held-key", "orders.fulfill",
		hex.EncodeToString(hash[:]), http.StatusOK, []byte(`{"dry_run":false,"result":{"held":true}}`)))
	require.NoError(t, holder.Commit(ctx))

	select {
	case w := <-answered:
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "true", w.Header().Get(api.ReplayedHeader))
		assert.JSONEq(t, `{"dry_run":false,"result":{"held":true}}`, w.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("the write never returned")
	}
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, o.ID), "the write did not run")
}

// wholesaleAwaitingPayment commits an open wholesale order on terms, as the
// portal places them.
func wholesaleAwaitingPayment(t *testing.T, opts ...testutil.OrderOption) *domain.Order {
	t.Helper()
	return orderWith(t, append([]testutil.OrderOption{
		testutil.WithOrderChannel(domain.OrderChannelWholesale),
		testutil.WithPaymentStatus(domain.PaymentStatusPendingInvoice),
	}, opts...)...)
}

func paymentOf(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var status string
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT payment_status FROM orders WHERE id = $1`, id).Scan(&status))
	return status
}

// The agent marks a wholesale order paid, citing the QuickBooks invoice it
// checked: the order is captured, the audit row carries the invoice and the
// token, and the customer hears only when the agent says so.
func TestAPIWrite_MarkPaidCitesTheInvoice(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d, auth.PermViewOrders, auth.PermSyncInvoices)

	quiet := wholesaleAwaitingPayment(t)
	// What orders.mark_paid's summary tells the agent to test: an order on
	// terms has an invoice, and it is markable while Hiri raised none in
	// QuickBooks (qb_invoice_id null), not while invoice is null.
	before := getOrder(t, wr, quiet.ID)
	require.NotNil(t, before.Invoice, "a wholesale order on terms has an invoice")
	assert.Nil(t, before.Invoice.QBInvoiceID)
	got := orderChange(t, wr.post("/api/v1/orders/"+quiet.ID.String()+"/mark-paid", "paid-1",
		`{"qb_invoice_number":" 1047 ","send_confirmation":false}`))
	assert.Equal(t, "captured", got.Result.Order.PaymentStatus)
	assert.Equal(t, "captured", paymentOf(t, quiet.ID))
	rows := auditRows(t, audit.AuditOrderMarkedPaid, quiet.ID)
	require.Len(t, rows, 1)
	assert.Equal(t, "1047", rows[0]["qb_invoice_number"], "trimmed")
	assert.Equal(t, fmt.Sprintf("token:%s", wr.tokenID), rows[0]["via"])
	assert.Equal(t, false, rows[0]["emailed"])
	assert.Zero(t, emailJobs(t, "email:invoice_paid", quiet.ID))

	told := wholesaleAwaitingPayment(t, testutil.WithPaymentStatus(domain.PaymentStatusOverdue))
	orderChange(t, wr.post("/api/v1/orders/"+told.ID.String()+"/mark-paid", "paid-2",
		`{"qb_invoice_number":"1048","send_confirmation":true}`))
	assert.Equal(t, 1, emailJobs(t, "email:invoice_paid", told.ID))

	// A retry with the key is the same answer, and emails no one again.
	orderChange(t, wr.post("/api/v1/orders/"+told.ID.String()+"/mark-paid", "paid-2",
		`{"qb_invoice_number":"1048","send_confirmation":true}`))
	assert.Equal(t, 1, emailJobs(t, "email:invoice_paid", told.ID))
	// A new key on a paid order is refused, and emails no one either.
	apiErrorBody(t, wr.post("/api/v1/orders/"+told.ID.String()+"/mark-paid", "paid-3",
		`{"qb_invoice_number":"1048","send_confirmation":true}`), http.StatusUnprocessableEntity)
	assert.Equal(t, 1, emailJobs(t, "email:invoice_paid", told.ID))
}

// A dry run says what marking paid would do and leaves the order, the
// audit log and the email queue alone.
func TestAPIWrite_MarkPaidDryRun(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d, auth.PermViewOrders, auth.PermSyncInvoices)
	o := wholesaleAwaitingPayment(t)

	w := wr.post("/api/v1/orders/"+o.ID.String()+"/mark-paid?dry_run=1", "dry-paid",
		`{"qb_invoice_number":"1049","send_confirmation":true}`)
	got := orderChange(t, w)
	assert.True(t, got.DryRun)
	assert.Equal(t, "captured", got.Result.Order.PaymentStatus)
	assert.Equal(t, "pending_invoice", paymentOf(t, o.ID))
	assert.Empty(t, auditRows(t, audit.AuditOrderMarkedPaid, o.ID))
	assert.Zero(t, emailJobs(t, "email:invoice_paid", o.ID))
}

// Only an open wholesale order awaiting payment can be marked, both fields
// are required, and the invoice number fits QuickBooks'.
func TestAPIWrite_MarkPaidRefuses(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d, auth.PermViewOrders, auth.PermSyncInvoices)
	body := `{"qb_invoice_number":"1050","send_confirmation":true}`

	for name, o := range map[string]*domain.Order{
		"retail order": orderWith(t, testutil.WithPaymentStatus(domain.PaymentStatusPendingInvoice)),
		"already paid": wholesaleAwaitingPayment(t, testutil.WithPaymentStatus(domain.PaymentStatusCaptured)),
		"cancelled":    wholesaleAwaitingPayment(t, testutil.WithOrderStatus(domain.OrderStatusCancelled)),
		"refunded":     wholesaleAwaitingPayment(t, testutil.WithOrderStatus(domain.OrderStatusRefunded)),
	} {
		before := paymentOf(t, o.ID)
		apiErrorBody(t, wr.post("/api/v1/orders/"+o.ID.String()+"/mark-paid", "refuse-paid-"+o.ID.String(), body), http.StatusUnprocessableEntity)
		assert.Equal(t, before, paymentOf(t, o.ID), name)
		assert.Zero(t, emailJobs(t, "email:invoice_paid", o.ID), name)
	}

	o := wholesaleAwaitingPayment(t)
	path := "/api/v1/orders/" + o.ID.String() + "/mark-paid"
	for i, bad := range []string{
		`{"send_confirmation":false}`,
		`{"qb_invoice_number":"   ","send_confirmation":false}`,
		`{"qb_invoice_number":"1051"}`,
		`{"qb_invoice_number":"` + strings.Repeat("9", api.MaxQBInvoiceNumberLen+1) + `","send_confirmation":false}`,
		``,
	} {
		apiErrorBody(t, wr.post(path, fmt.Sprintf("bad-paid-%d", i), bad), http.StatusBadRequest)
	}
	assert.Equal(t, "pending_invoice", paymentOf(t, o.ID))
	orderChange(t, wr.post(path, "paid-max", `{"qb_invoice_number":"`+strings.Repeat("9", api.MaxQBInvoiceNumberLen)+`","send_confirmation":false}`))
}

// Marking paid needs invoices:sync: orders:fulfill, which the steps take,
// is not enough.
func TestAPIWrite_MarkPaidNeedsInvoicesSync(t *testing.T) {
	d := newWriteTestDeps(t)
	fulfiller := newWriter(t, d, auth.PermViewOrders, auth.PermUpdateFulfillment)
	o := wholesaleAwaitingPayment(t)
	apiErrorBody(t, fulfiller.post("/api/v1/orders/"+o.ID.String()+"/mark-paid", "no-sync",
		`{"qb_invoice_number":"1052","send_confirmation":false}`), http.StatusForbidden)
	assert.Equal(t, "pending_invoice", paymentOf(t, o.ID))
}

// getOrder reads an order through orders.get.
func getOrder(t *testing.T, wr writer, id uuid.UUID) api.Order {
	t.Helper()
	w := wr.get("/api/v1/orders/" + id.String())
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var o api.Order
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &o))
	return o
}

// Fulfill, ready for pickup and out for delivery refuse an unpaid order
// unless the body says allow_unpaid, which the agent sends only when a person
// has approved it. A step that went ahead unpaid says so in its audit row.
func TestAPIWrite_UnpaidNeedsAllowUnpaid(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	pickup := testutil.WithShippingMethod(domain.ShippingMethodPickup)
	local := testutil.WithShippingMethod(domain.ShippingMethodLocalDelivery)

	for _, c := range []struct {
		name, step, action, email string
		order                     *domain.Order
		after                     string
	}{
		{"wholesale on terms fulfilled", "fulfill", audit.AuditOrderFulfilled, "", wholesaleAwaitingPayment(t), "fulfilled"},
		{"overdue wholesale fulfilled", "fulfill", audit.AuditOrderFulfilled, "", wholesaleAwaitingPayment(t, testutil.WithPaymentStatus(domain.PaymentStatusOverdue)), "fulfilled"},
		{"invoiced wholesale fulfilled", "fulfill", audit.AuditOrderFulfilled, "", wholesaleAwaitingPayment(t, testutil.WithPaymentStatus(domain.PaymentStatusInvoiced)), "fulfilled"},
		{"part-paid wholesale fulfilled", "fulfill", audit.AuditOrderFulfilled, "", wholesaleAwaitingPayment(t, testutil.WithPaymentStatus(domain.PaymentStatusPartiallyPaid)), "fulfilled"},
		{"unpaid pickup made ready", "ready-for-pickup", audit.AuditOrderReadyForPickup, "email:order_ready_for_pickup", wholesaleAwaitingPayment(t, pickup), "ready_for_pickup"},
		{"unpaid delivery sent out", "out-for-delivery", audit.AuditOrderOutForDelivery, "email:order_out_for_delivery", orderWith(t, local, testutil.WithPaymentStatus(domain.PaymentStatusAwaiting)), "shipped"},
	} {
		path := "/api/v1/orders/" + c.order.ID.String() + "/" + c.step
		for i, body := range []string{"", `{}`, `{"allow_unpaid":false}`} {
			refused := apiErrorBody(t, wr.post(path, fmt.Sprintf("refuse-%d-%s", i, c.order.ID), body), http.StatusConflict)
			assert.Contains(t, refused.Error, "order is not paid", c.name)
			assert.NotContains(t, refused.Error, "past this step", c.name)
		}
		assert.Equal(t, "unfulfilled", fulfillmentOf(t, c.order.ID), c.name)
		if c.email != "" {
			assert.Zero(t, emailJobs(t, c.email, c.order.ID), c.name)
		}

		got := orderChange(t, wr.post(path, "allow-"+c.order.ID.String(), `{"allow_unpaid":true}`))
		assert.Equal(t, c.after, got.Result.Order.FulfillmentStatus, c.name)
		if c.email != "" {
			assert.Equal(t, 1, emailJobs(t, c.email, c.order.ID), c.name)
		}
		rows := auditRows(t, c.action, c.order.ID)
		require.Len(t, rows, 1, c.name)
		assert.Equal(t, true, rows[0]["unpaid_allowed"], c.name)
		assert.Equal(t, string(c.order.PaymentStatus), rows[0]["payment_status"], c.name)
		assert.Equal(t, fmt.Sprintf("token:%s", wr.tokenID), rows[0]["via"], c.name)
	}
}

// allow_unpaid lets a wholesale order on terms be fulfilled, not a retail
// order whose payment failed or never came in.
func TestAPIWrite_AllowUnpaidIsForTermsOnly(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	for _, status := range []domain.PaymentStatus{domain.PaymentStatusFailed, domain.PaymentStatusAwaiting, domain.PaymentStatusAuthorized} {
		o := orderWith(t, testutil.WithPaymentStatus(status))
		apiErrorBody(t, wr.post("/api/v1/orders/"+o.ID.String()+"/fulfill", "retail-"+o.ID.String(), `{"allow_unpaid":true}`), http.StatusConflict)
		assert.Equal(t, "unfulfilled", fulfillmentOf(t, o.ID), status)
	}
	waiting := wholesaleAwaitingPayment(t,
		testutil.WithShippingMethod(domain.ShippingMethodPickup),
		testutil.WithFulfillmentStatus(domain.FulfillmentStatusReadyForPickup))
	apiErrorBody(t, wr.post("/api/v1/orders/"+waiting.ID.String()+"/fulfill", "waiting-terms", `{"allow_unpaid":true}`), http.StatusConflict)
	assert.Equal(t, "ready_for_pickup", fulfillmentOf(t, waiting.ID), "an order on terms past fulfillment")

	closed := wholesaleAwaitingPayment(t, testutil.WithOrderStatus(domain.OrderStatusCancelled))
	apiErrorBody(t, wr.post("/api/v1/orders/"+closed.ID.String()+"/fulfill", "closed-terms", `{"allow_unpaid":true}`), http.StatusConflict)
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, closed.ID), "a cancelled order on terms")
}

// A paid order needs no body, and its audit row claims nothing.
func TestAPIWrite_PaidStepsNeedNoBody(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d)
	o := orderOf(t, domain.ShippingMethodPickup)
	orderChange(t, wr.post("/api/v1/orders/"+o.ID.String()+"/ready-for-pickup", "paid-ready", ""))
	rows := auditRows(t, audit.AuditOrderReadyForPickup, o.ID)
	require.Len(t, rows, 1)
	assert.NotContains(t, rows[0], "unpaid_allowed")
}

// The admin's buttons keep their rules: a pickup or delivery order goes
// ahead unpaid, as it always has, and an order on terms is not fulfilled.
func TestAdminOrderSteps_KeepTheirUnpaidRules(t *testing.T) {
	d := newWriteTestDeps(t)
	post := func(h http.HandlerFunc, id uuid.UUID, step string) int {
		r := httptest.NewRequest(http.MethodPost, "/admin/orders/"+id.String()+"/"+step, nil)
		r.SetPathValue("id", id.String())
		w := httptest.NewRecorder()
		h(w, r)
		return w.Code
	}

	ready := wholesaleAwaitingPayment(t, testutil.WithShippingMethod(domain.ShippingMethodPickup))
	assert.Equal(t, http.StatusSeeOther, post(d.handleAdminOrderReadyForPickup, ready.ID, "ready-for-pickup"))
	assert.Equal(t, "ready_for_pickup", fulfillmentOf(t, ready.ID))

	out := wholesaleAwaitingPayment(t, testutil.WithShippingMethod(domain.ShippingMethodLocalDelivery))
	assert.Equal(t, http.StatusSeeOther, post(d.handleAdminOrderOutForDelivery, out.ID, "out-for-delivery"))
	assert.Equal(t, "shipped", fulfillmentOf(t, out.ID))

	terms := wholesaleAwaitingPayment(t)
	assert.NotEqual(t, http.StatusSeeOther, post(d.handleAdminOrderFulfill, terms.ID, "fulfill"))
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, terms.ID))

	// The batch actions too.
	ctx := context.Background()
	readyBatch := wholesaleAwaitingPayment(t, testutil.WithShippingMethod(domain.ShippingMethodPickup))
	outcome, err := d.OrderService.MarkReadyForPickupBatch(ctx, testPool, []uuid.UUID{readyBatch.ID}, testutil.TestActor())
	require.NoError(t, err)
	assert.Empty(t, outcome.Failed)
	assert.Equal(t, "ready_for_pickup", fulfillmentOf(t, readyBatch.ID))

	outBatch := wholesaleAwaitingPayment(t, testutil.WithShippingMethod(domain.ShippingMethodLocalDelivery))
	outcome, err = d.OrderService.MarkOutForDeliveryBatch(ctx, testPool, []uuid.UUID{outBatch.ID}, testutil.TestActor())
	require.NoError(t, err)
	assert.Empty(t, outcome.Failed)
	assert.Equal(t, "shipped", fulfillmentOf(t, outBatch.ID))
}
