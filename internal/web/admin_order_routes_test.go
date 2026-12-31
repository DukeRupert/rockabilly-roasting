package web

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
)

// orderRoutePerms is the decision for every route registerOrderRoutes mounts:
// the permission a role needs to get through. A route mounted there that is
// not listed here fails the test, and so does a listing with no route.
var orderRoutePerms = map[string]string{
	// Reading orders.
	"GET /admin/orders":                       auth.PermViewOrders,
	"GET /admin/orders/wholesale":             auth.PermViewOrders,
	"GET /admin/orders/{id}":                  auth.PermViewOrders,
	"GET /admin/orders/{id}/packing-slip":     auth.PermViewOrders,
	"GET /admin/orders/batch/packing-slips":   auth.PermViewOrders,
	"GET /admin/orders/{id}/invoice":          auth.PermViewOrders,
	"GET /admin/orders/batch/invoices":        auth.PermViewOrders,
	"GET /admin/fulfillment":                  auth.PermViewOrders,
	"GET /admin/wholesale/fulfillment":        auth.PermViewOrders,
	"GET /admin/fulfillment/load-list":        auth.PermViewOrders,
	"GET /admin/fulfillment/load-list/totals": auth.PermViewOrders,
	"GET /admin/fulfillment/load-list/print":  auth.PermViewOrders,
	"POST /admin/orders/{id}/internal-note":   auth.PermViewOrders,

	// Fulfilling.
	"POST /admin/orders/{id}/fulfill":                         auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/ship":                            auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/revert-fulfillment":              auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/revert-shipment":                 auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/ready-for-pickup":                auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/picked-up":                       auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/out-for-delivery":                auth.PermUpdateFulfillment,
	"POST /admin/orders/batch/fulfill":                        auth.PermUpdateFulfillment,
	"POST /admin/orders/batch/ship":                           auth.PermUpdateFulfillment,
	"POST /admin/orders/batch/ready-for-pickup":               auth.PermUpdateFulfillment,
	"POST /admin/orders/batch/picked-up":                      auth.PermUpdateFulfillment,
	"POST /admin/orders/batch/out-for-delivery":               auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/shipping-method":                 auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/convert-to-local":                auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/shipping-address":                auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/line-items/{lineItemID}/variant": auth.PermUpdateFulfillment,
	"GET /admin/orders/{id}/lines":                            auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/lines":                           auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/line-items/{lineItemID}/picks":   auth.PermUpdateFulfillment,
	"GET /admin/orders/{id}/rates":                            auth.PermUpdateFulfillment,
	"POST /admin/orders/{id}/label":                           auth.PermUpdateFulfillment,
	"POST /admin/orders/labels":                               auth.PermUpdateFulfillment,
	"GET /admin/shipments/{id}/label":                         auth.PermUpdateFulfillment,
	"POST /admin/shipments/{id}/refund":                       auth.PermUpdateFulfillment,
	// The driver marks a wholesale order paid when they collect on delivery;
	// finance does too (orderRouteAlsoPerms).
	"POST /admin/orders/{id}/mark-paid": auth.PermUpdateFulfillment,

	// Money.
	"POST /admin/orders/{id}/cancel": auth.PermIssueRefunds,
	"POST /admin/orders/{id}/refund": auth.PermIssueRefunds,

	// Taking an order for a customer.
	"GET /admin/orders/new":           auth.PermCreateDraftOrders,
	"GET /admin/orders/new/customers": auth.PermCreateDraftOrders,
	"POST /admin/orders/new":          auth.PermCreateDraftOrders,
}

var allStaffRoles = []domain.StaffRole{
	domain.StaffRoleAdmin, domain.StaffRoleFulfillment, domain.StaffRoleFinance,
	domain.StaffRoleCatalog, domain.StaffRoleSupport, domain.StaffRoleViewer,
}

// recordingMux registers on a real mux and remembers each pattern, so the
// permission test covers every route, including ones added later.
type recordingMux struct {
	*http.ServeMux
	patterns []string
}

func (m *recordingMux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, h)
}

// fillPath turns "POST /admin/orders/{id}/ship" into a method and a path with
// fresh IDs.
func fillPath(pattern string) (string, string) {
	method, path, _ := strings.Cut(pattern, " ")
	for strings.Contains(path, "{") {
		i := strings.Index(path, "{")
		j := strings.Index(path, "}")
		path = path[:i] + uuid.NewString() + path[j+1:]
	}
	return method, path
}

// orderRouteAlsoPerms lists the routes a second permission also opens.
var orderRouteAlsoPerms = map[string][]string{
	"POST /admin/orders/{id}/mark-paid": {auth.PermIssueRefunds},
}

// mayPass reports whether role holds a permission that opens pattern.
func mayPass(role domain.StaffRole, pattern string) bool {
	if auth.HasPermission(role, orderRoutePerms[pattern]) {
		return true
	}
	for _, p := range orderRouteAlsoPerms[pattern] {
		if auth.HasPermission(role, p) {
			return true
		}
	}
	return false
}

// serveAs sends a request as a staffer of role and reports the status. A
// handler that panics on the thin test wiring got past the gate, which is all
// these tests ask.
func serveAs(m http.Handler, role domain.StaffRole, method, path string) (code int) {
	r := httptest.NewRequest(method, path, nil)
	r = r.WithContext(auth.WithStaff(r.Context(), &domain.Staff{ID: uuid.New(), Name: "S", Role: role, IsActive: true}))
	w := httptest.NewRecorder()
	defer func() {
		if recover() != nil {
			code = -1
		}
	}()
	m.ServeHTTP(w, r)
	return w.Code
}

func orderMux(d *Deps) *recordingMux {
	m := &recordingMux{ServeMux: http.NewServeMux()}
	d.registerOrderRoutes(m)
	return m
}

// Every order route checks its permission before its handler runs: a role
// without it gets a 403, a role with it gets past the gate.
func TestOrderRoutes_EachNeedsItsPermission(t *testing.T) {
	m := orderMux(newTestDeps())

	registered := append([]string(nil), m.patterns...)
	decided := make([]string, 0, len(orderRoutePerms))
	for p := range orderRoutePerms {
		decided = append(decided, p)
	}
	sort.Strings(registered)
	sort.Strings(decided)
	require.Equal(t, decided, registered, "every order route has a decided permission, and every decision a route")

	for _, pattern := range m.patterns {
		method, path := fillPath(pattern)
		for _, role := range allStaffRoles {
			want := mayPass(role, pattern)
			code := serveAs(m, role, method, path)
			assert.Equal(t, want, code != http.StatusForbidden, "%s as %s: %d", pattern, role, code)
		}
	}
}

// The grants the decision rests on, spelled out, so a change to the role map
// that moves who can refund or ship breaks here as well as there.
func TestOrderRoutes_WhoGetsThrough(t *testing.T) {
	m := orderMux(newTestDeps())
	cases := []struct {
		pattern string
		through []domain.StaffRole
	}{
		{"GET /admin/orders/{id}", []domain.StaffRole{domain.StaffRoleAdmin, domain.StaffRoleFulfillment, domain.StaffRoleFinance, domain.StaffRoleSupport, domain.StaffRoleViewer}},
		{"POST /admin/orders/{id}/ship", []domain.StaffRole{domain.StaffRoleAdmin, domain.StaffRoleFulfillment}},
		{"POST /admin/orders/{id}/refund", []domain.StaffRole{domain.StaffRoleAdmin, domain.StaffRoleFinance}},
		{"POST /admin/orders/{id}/cancel", []domain.StaffRole{domain.StaffRoleAdmin, domain.StaffRoleFinance}},
		{"POST /admin/orders/{id}/mark-paid", []domain.StaffRole{domain.StaffRoleAdmin, domain.StaffRoleFulfillment, domain.StaffRoleFinance}},
		{"POST /admin/orders/new", []domain.StaffRole{domain.StaffRoleAdmin, domain.StaffRoleSupport}},
	}
	for _, c := range cases {
		method, path := fillPath(c.pattern)
		for _, role := range allStaffRoles {
			want := false
			for _, r := range c.through {
				want = want || r == role
			}
			code := serveAs(m, role, method, path)
			assert.Equal(t, want, code != http.StatusForbidden, "%s as %s: %d", c.pattern, role, code)
		}
	}
}

// A route that opens to either of two permissions still narrows to a token's
// scopes: finance holds orders:refund, but a token scoped to orders:view
// alone does not get through mark-paid.
func TestOrderRoutes_EitherGateHonoursTokenScopes(t *testing.T) {
	m := orderMux(newTestDeps())
	method, path := fillPath("POST /admin/orders/{id}/mark-paid")
	send := func(scopes ...string) int {
		r := httptest.NewRequest(method, path, nil)
		ctx := auth.WithStaff(r.Context(), &domain.Staff{ID: uuid.New(), Name: "F", Role: domain.StaffRoleFinance, IsActive: true})
		ctx = auth.WithAPIToken(ctx, auth.APIToken{ID: uuid.New(), Scopes: scopes})
		w := httptest.NewRecorder()
		defer func() { _ = recover() }()
		m.ServeHTTP(w, r.WithContext(ctx))
		return w.Code
	}
	assert.Equal(t, http.StatusForbidden, send(auth.PermViewOrders))
	assert.NotEqual(t, http.StatusForbidden, send(auth.PermIssueRefunds))
}
