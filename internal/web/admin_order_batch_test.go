package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/testutil"
)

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
}

func TestOrderBatch_ShipRefusesUnfulfilledAndLocalOrders(t *testing.T) {
	d := newWriteTestDeps(t)
	unfulfilled := orderWith(t)
	pickup := orderWith(t, testutil.WithShippingMethod(domain.ShippingMethodPickup),
		testutil.WithFulfillmentStatus(domain.FulfillmentStatusFulfilled))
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
