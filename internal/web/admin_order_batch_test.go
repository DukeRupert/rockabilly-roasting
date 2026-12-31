package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// buyLabel gives an order a bought label with the given refund status.
func buyLabel(t *testing.T, orderID uuid.UUID, refund domain.RefundStatus) {
	t.Helper()
	ctx := context.Background()
	staff := commitStaff(t, domain.StaffRoleFulfillment)
	require.NoError(t, store.Tx(ctx, testPool, func(tx pgx.Tx) error {
		sh, err := store.NewShippingStore().CreateShipment(ctx, tx, store.CreateShipmentParams{
			OrderID: orderID, Status: domain.ShipmentStatusLabelCreated, Provider: "shippo",
			TrackingNumber: "TRK" + uuid.NewString()[:12], CarrierName: "USPS", ServiceName: "Ground",
			LabelCurrency: "USD", CreatedBy: staff.ID,
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE shipments SET refund_status = $2 WHERE id = $1`, sh.ID, string(refund))
		return err
	}))
}

func postBatch(t *testing.T, h http.HandlerFunc, form url.Values) url.Values {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/admin/orders/batch", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "/admin/fulfillment", loc.Path)
	return loc.Query()
}

// The inbox flow: mark a batch fulfilled, and the same orders come back
// ticked so they can be marked shipped.
func TestOrderBatch_FulfillThenShipKeepsTheSelection(t *testing.T) {
	d := newWriteTestDeps(t)
	a, b := orderWith(t), orderWith(t)
	buyLabel(t, a.ID, domain.RefundStatusNone)
	buyLabel(t, b.ID, domain.RefundStatusNone)
	unpaid := orderWith(t, testutil.WithPaymentStatus(domain.PaymentStatusFailed))
	ids := strings.Join([]string{a.ID.String(), b.ID.String(), unpaid.ID.String()}, ",")

	q := postBatch(t, d.handleAdminOrderFulfillBatch, url.Values{"order_ids": {ids}})
	assert.Equal(t, "fulfilled", fulfillmentOf(t, a.ID))
	assert.Equal(t, "fulfilled", fulfillmentOf(t, b.ID))
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, unpaid.ID), "one refusal doesn't stop the rest, and unpaid is refused")
	assert.Equal(t, map[uuid.UUID]bool{a.ID: true, b.ID: true, unpaid.ID: true}, parseSelectedQuery(q))
	res := parseBatchResultQuery(q)
	require.NotNil(t, res)
	assert.Equal(t, 2, res.Succeeded)
	require.Len(t, res.Failures, 1)
	assert.Equal(t, "order is not paid, or is past this step", res.Failures[0].Reason, "a comma in the reason survives")

	// The page posts only the shippable ones, with the whole selection beside it.
	q = postBatch(t, d.handleAdminOrderShipBatch, url.Values{
		"order_ids":   {a.ID.String() + "," + b.ID.String()},
		"selected":    {ids},
		"return_view": {"ready_to_ship"},
	})
	assert.Equal(t, "shipped", fulfillmentOf(t, a.ID))
	assert.Equal(t, "shipped", fulfillmentOf(t, b.ID))
	assert.Equal(t, "ready_to_ship", q.Get("view"), "back to the tab it started from")
	assert.True(t, parseSelectedQuery(q)[unpaid.ID], "the order left behind stays ticked")
	assert.Equal(t, 2, parseBatchResultQuery(q).Succeeded)
	assert.Equal(t, 1, emailJobs(t, "email:order_shipped", a.ID))
}

// A batch ships only orders with a live label; the order page's own button
// still ships one without.
func TestOrderBatch_ShipNeedsALiveLabel(t *testing.T) {
	d := newWriteTestDeps(t)
	fulfilled := testutil.WithFulfillmentStatus(domain.FulfillmentStatusFulfilled)
	none, refunded, live := orderWith(t, fulfilled), orderWith(t, fulfilled), orderWith(t, fulfilled)
	buyLabel(t, refunded.ID, domain.RefundStatusRequested)
	buyLabel(t, live.ID, domain.RefundStatusFailed) // refund rejected: still live

	q := postBatch(t, d.handleAdminOrderShipBatch, url.Values{
		"order_ids": {strings.Join([]string{none.ID.String(), refunded.ID.String(), live.ID.String()}, ",")}})
	assert.Equal(t, "fulfilled", fulfillmentOf(t, none.ID))
	assert.Equal(t, "fulfilled", fulfillmentOf(t, refunded.ID))
	assert.Equal(t, "shipped", fulfillmentOf(t, live.ID))
	res := parseBatchResultQuery(q)
	require.Len(t, res.Failures, 2)
	assert.Equal(t, "no shipping label bought", res.Failures[0].Reason)

	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.SetPathValue("id", none.ID.String())
	d.handleAdminOrderShip(httptest.NewRecorder(), r)
	assert.Equal(t, "shipped", fulfillmentOf(t, none.ID))
}

func TestOrderBatch_ShipRefusesUnfulfilledAndLocalOrders(t *testing.T) {
	d := newWriteTestDeps(t)
	unfulfilled := orderWith(t)
	buyLabel(t, unfulfilled.ID, domain.RefundStatusNone)
	pickup := orderWith(t, testutil.WithShippingMethod(domain.ShippingMethodPickup),
		testutil.WithFulfillmentStatus(domain.FulfillmentStatusFulfilled))
	buyLabel(t, pickup.ID, domain.RefundStatusNone)
	q := postBatch(t, d.handleAdminOrderShipBatch, url.Values{"order_ids": {unfulfilled.ID.String() + "," + pickup.ID.String()}})
	assert.Equal(t, 0, parseBatchResultQuery(q).Succeeded)
	assert.Len(t, parseBatchResultQuery(q).Failures, 2)
	assert.Equal(t, "unfulfilled", fulfillmentOf(t, unfulfilled.ID))
	assert.Equal(t, "fulfilled", fulfillmentOf(t, pickup.ID))
}

// A full batch with every failure listed has to fit in a redirect URL.
func TestBuildBatchResultRedirect_FullBatchStaysUnder8KB(t *testing.T) {
	var ids []uuid.UUID
	var out app.BatchOutcome
	for range maxBatchOrderIDs {
		id := uuid.New()
		ids = append(ids, id)
		out.Failed = append(out.Failed, app.BatchFailure{OrderID: id, Reason: app.ErrDealersChoicePicksMissing.Error()})
	}
	assert.Less(t, len(buildBatchResultRedirect("/admin/wholesale/fulfillment", "ready_to_ship", "ready-for-pickup", out, ids)), 8192)
}
