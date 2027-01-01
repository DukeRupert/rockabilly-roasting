package admin

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

func batchRow(status domain.FulfillmentStatus, method domain.ShippingMethod) OrderRow {
	return OrderRow{Order: domain.Order{ID: uuid.New(), Status: domain.OrderStatusConfirmed,
		PaymentStatus: domain.PaymentStatusCaptured, FulfillmentStatus: status, ShippingMethod: method}}
}

func TestFulfillmentGroupAlpineState_SelectionAndEligibility(t *testing.T) {
	todo := batchRow(domain.FulfillmentStatusUnfulfilled, domain.ShippingMethodShipped)
	packed := batchRow(domain.FulfillmentStatusFulfilled, domain.ShippingMethodShipped)
	packed.LabelBought = true
	unlabeled := batchRow(domain.FulfillmentStatusFulfilled, domain.ShippingMethodShipped)
	got := fulfillmentGroupAlpineState(FulfillmentGroup{Rows: []OrderRow{todo, packed, unlabeled}},
		map[uuid.UUID]bool{packed.Order.ID: true, uuid.New(): true})
	assert.Contains(t, got, `selected: ["`+packed.Order.ID.String()+`"],`, "an order no longer listed is not selected")
	assert.Contains(t, got, `fulfillable: ["`+todo.Order.ID.String()+`"],`)
	assert.Contains(t, got, `shippable: ["`+packed.Order.ID.String()+`"],`, "only the packed order with a label")
}

// "Shipped" is a status; as the name of a method it read as already sent.
func TestShippingMethodLabel_CarrierIsNotCalledShipped(t *testing.T) {
	var b bytes.Buffer
	require.NoError(t, ShippingMethodBadge(domain.ShippingMethodShipped).Render(context.Background(), &b))
	assert.Contains(t, b.String(), "Carrier")
	assert.NotContains(t, b.String(), "Shipped")
}

func TestFulfillmentBatchVerbs_WhereTheyShow(t *testing.T) {
	const fulfill, ship = `action="/admin/orders/batch/fulfill"`, `action="/admin/orders/batch/ship"`
	for _, tc := range []struct {
		name, base, view string
		method           domain.ShippingMethod
		fulfill, ship    bool
	}{
		{"retail carrier", "/admin/fulfillment", "needs_action", domain.ShippingMethodShipped, true, true},
		{"retail ready to ship", "/admin/fulfillment", "ready_to_ship", domain.ShippingMethodShipped, false, true},
		{"retail pickup", "/admin/fulfillment", "needs_action", domain.ShippingMethodPickup, true, false},
		{"wholesale", "/admin/wholesale/fulfillment", "needs_action", domain.ShippingMethodShipped, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			require.NoError(t, FulfillmentListContent(FulfillmentListProps{BasePath: tc.base, View: tc.view,
				Groups:     GroupRowsByShippingMethod([]OrderRow{batchRow(domain.FulfillmentStatusFulfilled, tc.method)}),
				MerchantTZ: time.UTC, Now: time.Now()}).Render(context.Background(), &b))
			assert.Equal(t, tc.fulfill, bytes.Contains(b.Bytes(), []byte(fulfill)))
			assert.Equal(t, tc.ship, bytes.Contains(b.Bytes(), []byte(ship)))
		})
	}
}
