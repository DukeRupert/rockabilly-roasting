package web

import (
	"net/http"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/auth"
)

// apiHandlers is the handler for each route in api.Routes, by its name.
func (d *Deps) apiHandlers() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"whoami":                d.handleAPIWhoami,
		"describe":              d.handleAPIDescribe,
		"orders.list":           d.handleAPIOrdersList,
		"orders.get":            d.handleAPIOrdersGet,
		"fulfillment.queue":     d.handleAPIFulfillmentQueue,
		"fulfillment.load_list": d.handleAPILoadList,
		"products.list":         d.handleAPIProductsList,
		"products.get":          d.handleAPIProductsGet,
		"audit.list":            d.handleAPIAuditList,
		"jobs.dead":             d.handleAPIJobsDead,

		// Order writes.
		"orders.fulfill":            d.apiOrderUnpaidStep(d.OrderService.FulfillOrder),
		"orders.ship":               d.apiOrderStep(d.OrderService.ShipOrder),
		"orders.ready_for_pickup":   d.apiOrderUnpaidStep(d.OrderService.MarkReadyForPickup),
		"orders.picked_up":          d.apiOrderStep(d.OrderService.MarkPickedUp),
		"orders.out_for_delivery":   d.apiOrderUnpaidStep(d.OrderService.MarkOutForDelivery),
		"orders.revert_fulfillment": d.apiOrderStep(d.OrderService.RevertFulfillment),
		"orders.revert_shipment":    d.apiOrderStep(d.OrderService.RevertShipment),
		"orders.note":               d.handleAPIOrdersNote,
		"orders.mark_paid":          d.handleAPIOrdersMarkPaid,
		"orders.picks":              d.handleAPIOrdersPicks,
		"orders.save_picks":         d.handleAPIOrdersSavePicks,
	}
}

// handleAPIWhoami says who the token acts as and what it may do: the
// owner's role's permissions that are also the token's scopes.
func (d *Deps) handleAPIWhoami(w http.ResponseWriter, r *http.Request) {
	staff, ok := auth.StaffFromContext(r.Context())
	tok, hasToken := auth.APITokenFromContext(r.Context())
	if !ok || !hasToken {
		Error(w, r, app.ErrPermissionDenied)
		return
	}
	perms := []string{}
	for _, p := range auth.PermissionsFor(staff.Role) {
		if tok.Allows(p) {
			perms = append(perms, p)
		}
	}
	JSON(w, http.StatusOK, api.Whoami{
		Staff:       api.WhoamiStaff{ID: staff.ID.String(), Name: staff.Name, Role: string(staff.Role)},
		Token:       api.WhoamiToken{ID: tok.ID.String(), Name: tok.Name, Scopes: tok.Scopes, ExpiresAt: tok.ExpiresAt.UTC()},
		Permissions: perms,
	})
}

// handleAPIDescribe serves the route table.
func (d *Deps) handleAPIDescribe(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusOK, api.Describe(api.Routes))
}
