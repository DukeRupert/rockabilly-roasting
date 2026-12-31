package web

import (
	"net/http"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/auth"
)

// routeMux is the part of *http.ServeMux the route registrars use, so a test
// can record every pattern a registrar mounts.
type routeMux interface {
	Handle(pattern string, handler http.Handler)
}

// registerOrderRoutes mounts the admin's orders, fulfillment queue, load list
// and carrier labels. Each route needs a permission: reading orders
// orders:view, moving them along orders:fulfill, cancelling, refunding and
// recording a wholesale payment orders:refund, and taking an order for a
// customer orders:draft. TestOrderRoutes_EachNeedsItsPermission holds the
// decision for every route, so a new one is a decision rather than a default.
//
// Until these gates, every route here was open to any active staff role, so
// support and catalog could refund, cancel or ship. Ported from hiri-core's
// step 0 (a9b3500c); the dashboard panels it also gated are left open here.
func (d *Deps) registerOrderRoutes(mux routeMux) {
	gate := func(perm string) func(http.HandlerFunc) http.Handler {
		return func(h http.HandlerFunc) http.Handler { return d.requirePermission(perm, h) }
	}
	view := gate(auth.PermViewOrders)
	fulfill := gate(auth.PermUpdateFulfillment)
	refund := gate(auth.PermIssueRefunds)
	draft := gate(auth.PermCreateDraftOrders)
	// fulfillOrFinance lets through a role holding either: finance settles
	// invoices, the driver collects on delivery.
	fulfillOrFinance := func(h http.HandlerFunc) http.Handler {
		return d.requireAnyPermission([]string{auth.PermUpdateFulfillment, auth.PermIssueRefunds}, h)
	}

	// Reading orders.
	mux.Handle("GET /admin/orders", view(d.handleAdminOrderList))
	mux.Handle("GET /admin/orders/wholesale", view(d.handleAdminWholesaleOrderList))
	mux.Handle("GET /admin/orders/{id}", view(d.handleAdminOrderShow))
	mux.Handle("GET /admin/orders/{id}/packing-slip", view(d.handleAdminOrderPackingSlip))
	mux.Handle("GET /admin/orders/batch/packing-slips", view(d.handleAdminOrderPackingSlipBatch))
	mux.Handle("GET /admin/orders/{id}/invoice", view(d.handleAdminOrderInvoice))
	mux.Handle("GET /admin/orders/batch/invoices", view(d.handleAdminOrderInvoiceBatch))
	mux.Handle("GET /admin/fulfillment", view(d.handleAdminFulfillmentList))
	mux.Handle("GET /admin/wholesale/fulfillment", view(d.handleAdminWholesaleFulfillmentList))
	mux.Handle("GET /admin/fulfillment/load-list", view(d.handleAdminLoadList))
	mux.Handle("GET /admin/fulfillment/load-list/totals", view(d.handleAdminFulfillmentLoadListTotals))
	mux.Handle("GET /admin/fulfillment/load-list/print", view(d.handleAdminFulfillmentLoadListPrint))
	// A write, but whoever can open the order can annotate it.
	mux.Handle("POST /admin/orders/{id}/internal-note", view(d.handleAdminOrderInternalNote))

	// Fulfilling: moving an order along, and how it reaches the customer.
	mux.Handle("POST /admin/orders/{id}/fulfill", fulfill(d.handleAdminOrderFulfill))
	mux.Handle("POST /admin/orders/{id}/ship", fulfill(d.handleAdminOrderShip))
	mux.Handle("POST /admin/orders/{id}/revert-fulfillment", fulfill(d.handleAdminOrderRevertFulfillment))
	mux.Handle("POST /admin/orders/{id}/revert-shipment", fulfill(d.handleAdminOrderRevertShipment))
	mux.Handle("POST /admin/orders/{id}/ready-for-pickup", fulfill(d.handleAdminOrderReadyForPickup))
	mux.Handle("POST /admin/orders/{id}/picked-up", fulfill(d.handleAdminOrderPickedUp))
	mux.Handle("POST /admin/orders/{id}/out-for-delivery", fulfill(d.handleAdminOrderOutForDelivery))
	mux.Handle("POST /admin/orders/batch/fulfill", fulfill(d.handleAdminOrderFulfillBatch))
	mux.Handle("POST /admin/orders/batch/ship", fulfill(d.handleAdminOrderShipBatch))
	mux.Handle("POST /admin/orders/batch/ready-for-pickup", fulfill(d.handleAdminOrderReadyForPickupBatch))
	mux.Handle("POST /admin/orders/batch/picked-up", fulfill(d.handleAdminOrderPickedUpBatch))
	mux.Handle("POST /admin/orders/batch/out-for-delivery", fulfill(d.handleAdminOrderOutForDeliveryBatch))
	mux.Handle("POST /admin/orders/{id}/shipping-method", fulfill(d.handleAdminOrderShippingMethod))
	mux.Handle("POST /admin/orders/{id}/convert-to-local", fulfill(d.handleAdminOrderConvertToLocal))
	mux.Handle("POST /admin/orders/{id}/shipping-address", fulfill(d.handleAdminOrderShippingAddress))
	mux.Handle("POST /admin/orders/{id}/line-items/{lineItemID}/variant", fulfill(d.handleAdminOrderLineItemVariantUpdate))
	mux.Handle("POST /admin/orders/{id}/line-items/{lineItemID}/picks", fulfill(d.handleAdminOrderPicksSave))
	// Changing a wholesale order's lines before it is packed or invoiced,
	// repriced. Gated like the grind swap it extends: the people who fix a
	// wrong grind are the ones who fix a wrong size. It changes what the
	// customer will be billed, but no money moves until the invoice.
	mux.Handle("GET /admin/orders/{id}/lines", fulfill(d.handleAdminOrderLinesEdit))
	mux.Handle("POST /admin/orders/{id}/lines", fulfill(d.handleAdminOrderLinesSubmit))

	// Carrier labels spend money with Shippo, but buying one is part of
	// shipping, so they sit with fulfillment.
	mux.Handle("GET /admin/orders/{id}/rates", fulfill(d.handleAdminShipmentRates))
	mux.Handle("POST /admin/orders/{id}/label", fulfill(d.handleAdminShipmentLabelBuy))
	mux.Handle("POST /admin/orders/labels", fulfill(d.handleAdminShipmentBulkLabelCreate))
	mux.Handle("GET /admin/shipments/{id}/label", fulfill(d.handleAdminShipmentLabelDownload))
	mux.Handle("POST /admin/shipments/{id}/refund", fulfill(d.handleAdminShipmentRefundRequest))

	// Money: cancelling a paid order is a refund by another name.
	mux.Handle("POST /admin/orders/{id}/cancel", refund(d.handleAdminOrderCancel))
	mux.Handle("POST /admin/orders/{id}/refund", refund(d.handleAdminOrderRefund))

	// Marking a wholesale order paid records money received outside Stripe;
	// none moves. The driver marks it when they collect on delivery, and
	// finance when a payment clears, so either gets through (decided
	// 2026-12-07).
	mux.Handle("POST /admin/orders/{id}/mark-paid", fulfillOrFinance(d.handleAdminOrderMarkPaid))

	// Taking an order for a customer.
	mux.Handle("GET /admin/orders/new", draft(d.handleAdminOrderNew))
	mux.Handle("GET /admin/orders/new/customers", draft(d.handleAdminOrderNewCustomers))
	mux.Handle("POST /admin/orders/new", draft(d.handleAdminOrderCreate))
}

// requireAnyPermission is requirePermission for a route more than one kind of
// staff has a reason to use: a request that auth.Can any one of perms gets
// through (the role's grants, narrowed by a token's scopes).
func (d *Deps) requireAnyPermission(perms []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range perms {
			if auth.Can(r.Context(), p) {
				next.ServeHTTP(w, r)
				return
			}
		}
		Error(w, r, app.ErrPermissionDenied)
	})
}
