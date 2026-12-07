package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/store/sqlcgen"
)

// The JSON API's gate, through the real router. These tests commit: staff
// and tokens are fresh rows, and nothing assumes a table is empty.

// newAPITestDeps wires what NewRouter and the API's routes reach for.
func newAPITestDeps() *Deps {
	d := newTestDeps()
	d.Metrics = metrics.NewRegistry()
	d.RateLimiter = ratelimit.NewLimiter(ratelimit.NewMemoryStore(time.Minute))
	d.APITokenService = app.NewAPITokenService(store.NewAPITokenStore(), store.NewStaffStore(), audit.NewAuditWriter())
	d.ModuleService = app.NewModuleService(store.NewModuleStore(), audit.NewAuditWriter())
	d.CustomerService = app.NewCustomerService(store.NewCustomerStore(), audit.NewAuditWriter(), metrics.NewRegistry())
	d.FulfillmentService = app.NewFulfillmentService(store.NewFulfillmentStore(), store.NewShippingStore(), store.NewOrderStore(nil),
		store.NewBoxPresetStore(), store.NewCustomerStore(), store.NewCatalogStore(), nil, audit.NewAuditWriter(), metrics.NewRegistry())
	d.AuditQueryService = app.NewAuditQueryService(store.NewAuditStore())
	d.JobHealthService = app.NewJobHealthService(store.NewJobStore(), nil, audit.NewAuditWriter())
	d.MerchantTZ = time.UTC
	return d
}

// commitStaff commits an active staff member of role.
func commitStaff(t *testing.T, role domain.StaffRole) *domain.Staff {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	email := fmt.Sprintf("api-%s@example.com", id.String()[:8])
	_, err := sqlcgen.New(testPool).CreateStaff(ctx, sqlcgen.CreateStaffParams{
		ID: id, Email: email, Name: "API " + string(role), PasswordHash: "x", Role: string(role),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM api_tokens WHERE staff_id = $1`, id)
	})
	return &domain.Staff{ID: id, Email: email, Name: "API " + string(role), Role: role, IsActive: true}
}

// scopedToken commits a token for owner with scopes, made by an admin.
func scopedToken(t *testing.T, d *Deps, owner *domain.Staff, scopes ...string) (*domain.APIToken, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	actor := app.Actor{Type: domain.AuditActorTypeStaff, ID: &owner.ID, Name: owner.Name}
	tok, raw, err := d.APITokenService.Create(ctx, tx, owner, "agent "+uuid.NewString()[:8], scopes,
		time.Now().Add(app.DefaultAPITokenLifetime), actor)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	return tok, raw
}

func apiRequest(method, path, token string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

// apiErrorBody reads an error answer and checks it is the API's shape.
func apiErrorBody(t *testing.T, w *httptest.ResponseRecorder, status int) api.ErrorBody {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var body api.ErrorBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	assert.Equal(t, api.CodeForStatus(status), body.Code)
	assert.NotEmpty(t, body.Error)
	assert.NotEmpty(t, body.RequestID)
	assert.Equal(t, w.Header().Get("X-Request-ID"), body.RequestID)
	return body
}

func revokeToken(t *testing.T, d *Deps, tok *domain.APIToken, by *domain.Staff) {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, d.APITokenService.Revoke(ctx, tx, tok.ID, app.Actor{Type: domain.AuditActorTypeStaff, ID: &by.ID, Name: by.Name}))
	require.NoError(t, tx.Commit(ctx))
}

// Every way a token fails is the same JSON 401 with a Bearer challenge, never
// a redirect to the sign-in page, and never a word about which part was wrong.
func TestAPIGate_EveryBadTokenIsTheSame401(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	owner := commitStaff(t, domain.StaffRoleAdmin)
	_, good := scopedToken(t, d, owner, auth.PermViewOrders)
	expired, expiredRaw := scopedToken(t, d, owner, auth.PermViewOrders)
	_, err := testPool.Exec(context.Background(),
		`UPDATE api_tokens SET created_at = now() - interval '2 days', expires_at = now() - interval '1 second' WHERE id = $1`, expired.ID)
	require.NoError(t, err)
	revoked, revokedRaw := scopedToken(t, d, owner, auth.PermViewOrders)
	revokeToken(t, d, revoked, owner)
	inactive := commitStaff(t, domain.StaffRoleAdmin)
	_, inactiveRaw := scopedToken(t, d, inactive, auth.PermViewOrders)
	_, err = testPool.Exec(context.Background(), `UPDATE staff SET is_active = false WHERE id = $1`, inactive.ID)
	require.NoError(t, err)
	id, _, err := auth.ParseAPIToken(good)
	require.NoError(t, err)
	other, err := auth.NewAPITokenSecret()
	require.NoError(t, err)

	cases := map[string]func(*http.Request){
		"missing":        func(r *http.Request) {},
		"not bearer":     func(r *http.Request) { r.Header.Set("Authorization", "Basic "+good) },
		"empty bearer":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") },
		"malformed":      func(r *http.Request) { r.Header.Set("Authorization", "Bearer hiri_pat_nope") },
		"wrong secret":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+auth.FormatAPIToken(id, other)) },
		"expired":        func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+expiredRaw) },
		"revoked":        func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+revokedRaw) },
		"inactive owner": func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+inactiveRaw) },
		"session cookie": func(r *http.Request) { r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: uuid.NewString()}) },
		"token in query": func(r *http.Request) { r.URL.RawQuery = "token=" + good },
	}
	var first string
	n := 0
	for name, set := range cases {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		// Each from its own address: ten failures from one is the limit.
		n++
		r.RemoteAddr = fmt.Sprintf("203.0.113.%d:4000", n)
		set(r)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		body := apiErrorBody(t, w, http.StatusUnauthorized)
		assert.True(t, strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Bearer"), name)
		assert.Empty(t, w.Header().Get("Location"), "%s: never a redirect", name)
		assert.Contains(t, w.Header().Get("Cache-Control"), "no-store", name)
		for _, word := range []string{"expired", "revoked", "secret", "malformed", "inactive", "unknown"} {
			assert.NotContains(t, strings.ToLower(body.Error), word, "%s: the answer names no reason", name)
		}
		if first == "" {
			first = body.Error
		}
		assert.Equal(t, first, body.Error, "%s: the same message as the others", name)
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, apiRequest(http.MethodGet, "/api/v1/whoami", good))
	assert.Equal(t, http.StatusOK, w.Code, "the good token gets through: %s", w.Body.String())
}

// whoami says who the token acts as and what it may do: the role's
// permissions narrowed to the token's scopes. The agent role is the shop
// computer's account.
func TestAPIWhoami(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	agent := commitStaff(t, domain.StaffRoleAgent)
	tok, raw := scopedToken(t, d, agent, auth.PermViewOrders, auth.PermViewInvoices)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, apiRequest(http.MethodGet, "/api/v1/whoami", raw))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Header().Get("Cache-Control"), "no-store")
	assert.NotContains(t, w.Body.String(), raw)

	var got api.Whoami
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, agent.ID.String(), got.Staff.ID)
	assert.Equal(t, "agent", got.Staff.Role)
	assert.Equal(t, tok.ID.String(), got.Token.ID)
	assert.Equal(t, []string{auth.PermViewInvoices, auth.PermViewOrders}, got.Permissions)
}

// describe serves the route table, each route's parameters as a JSON Schema.
func TestAPIDescribe(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	_, raw := scopedToken(t, d, commitStaff(t, domain.StaffRoleCatalog), auth.PermViewProducts)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, apiRequest(http.MethodGet, "/api/v1/describe", raw))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var got api.Description
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Len(t, got.Routes, len(api.Routes))
	for i, r := range api.Routes {
		assert.Equal(t, r.Name, got.Routes[i].Name)
		assert.Equal(t, r.Path, got.Routes[i].Path)
		assert.Equal(t, "object", got.Routes[i].InputSchema["type"])
	}
}

// Under /api/v1/ every answer is JSON: a path no route claims, a method a
// route does not take, and a bad parameter.
func TestAPI_UnknownPathsMethodsAndParamsAreJSON(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	_, raw := scopedToken(t, d, commitStaff(t, domain.StaffRoleAdmin), auth.PermViewOrders)
	send := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, apiRequest(method, path, raw))
		return w
	}

	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		apiErrorBody(t, send(method, "/api/v1/no-such-thing"), http.StatusNotFound)
	}
	w := send(http.MethodPost, "/api/v1/whoami")
	apiErrorBody(t, w, http.StatusMethodNotAllowed)
	assert.Equal(t, http.MethodGet, w.Header().Get("Allow"))

	for path, says := range map[string]string{
		"/api/v1/orders?nope=1":              `takes no parameter "nope"`,
		"/api/v1/orders?channel=both":        "channel is one of",
		"/api/v1/orders?limit=0":             "limit is 1 to 200",
		"/api/v1/orders?limit=x":             "whole number",
		"/api/v1/orders?customer_id=x":       "customer_id is an id",
		"/api/v1/orders?status=a&status=b":   "more than once",
		"/api/v1/orders?dry_run=1":           `takes no parameter "dry_run"`,
		"/api/v1/fulfillment?view=load_list": "view is one of",
	} {
		body := apiErrorBody(t, send(http.MethodGet, path), http.StatusBadRequest)
		assert.Contains(t, body.Error, says, path)
	}
	apiErrorBody(t, send(http.MethodGet, "/api/v1/orders/not-an-id"), http.StatusNotFound)
	apiErrorBody(t, send(http.MethodGet, "/api/v1/orders/"+uuid.NewString()), http.StatusNotFound)
}

// The global per-address limit answers an API request in JSON: the API's
// marker sits outside it.
func TestAPI_GlobalLimitAnswersInJSON(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	ip := "198.51.100.250"
	for range ratelimit.GlobalIPLimit {
		_, _, _, err := d.RateLimiter.Allow(context.Background(), ratelimit.GlobalIPKey(ip), ratelimit.GlobalIPLimit, ratelimit.GlobalWindow)
		require.NoError(t, err)
	}
	r := apiRequest(http.MethodGet, "/api/v1/whoami", "")
	r.RemoteAddr = ip + ":4000"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	apiErrorBody(t, w, http.StatusTooManyRequests)
}

// A browser on another site posting to the API is still refused, as every
// other cross-origin write is; and it is told so in JSON.
func TestAPI_CrossOriginBrowserPostIsRefused(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	_, raw := scopedToken(t, d, commitStaff(t, domain.StaffRoleAdmin), auth.PermViewOrders)

	r := apiRequest(http.MethodPost, "/api/v1/whoami", raw)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	apiErrorBody(t, w, http.StatusForbidden)
}

// Ten failed authentications from an address in fifteen minutes, then a JSON
// 429; a success does not count against it.
func TestAPI_FailedAuthenticationIsLimited(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	_, good := scopedToken(t, d, commitStaff(t, domain.StaffRoleAdmin), auth.PermViewOrders)
	ip := "198.51.100." + fmt.Sprint(time.Now().UnixNano()%200+1)

	send := func(token string) *httptest.ResponseRecorder {
		r := apiRequest(http.MethodGet, "/api/v1/whoami", token)
		r.RemoteAddr = ip + ":4000"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for range 5 {
		assert.Equal(t, http.StatusOK, send(good).Code, "a success is released")
	}
	for i := range 10 {
		assert.Equal(t, http.StatusUnauthorized, send("hiri_pat_bad").Code, "failure %d", i+1)
	}
	w := send("hiri_pat_bad")
	apiErrorBody(t, w, http.StatusTooManyRequests)
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	apiErrorBody(t, send(good), http.StatusTooManyRequests)
}

// One token may make 120 requests a minute; another has its own count.
func TestAPI_PerTokenLimit(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	owner := commitStaff(t, domain.StaffRoleAdmin)
	_, raw := scopedToken(t, d, owner, auth.PermViewOrders)
	_, other := scopedToken(t, d, owner, auth.PermViewOrders)

	send := func(token string) *httptest.ResponseRecorder {
		r := apiRequest(http.MethodGet, "/api/v1/whoami", token)
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:4000", time.Now().UnixNano()%250+1)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for i := range ratelimit.APITokenLimit {
		require.Equal(t, http.StatusOK, send(raw).Code, "request %d", i+1)
	}
	w := send(raw)
	apiErrorBody(t, w, http.StatusTooManyRequests)
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.Equal(t, http.StatusOK, send(other).Code, "another token has its own count")
}

// The routes the table names are gated as it says: a token without the scope,
// or a role without the permission, gets a JSON 403.
func TestAPIRoutes_PermissionGates(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	send := func(path, token string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, apiRequest(http.MethodGet, path, token))
		return w
	}
	admin := commitStaff(t, domain.StaffRoleAdmin)
	catalog := commitStaff(t, domain.StaffRoleCatalog)
	agent := commitStaff(t, domain.StaffRoleAgent)
	_, scoped := scopedToken(t, d, admin, auth.PermViewOrders)
	_, unscoped := scopedToken(t, d, admin, auth.PermViewProducts)
	_, roleless := scopedToken(t, d, catalog, auth.PermViewProducts)
	_, agentTok := scopedToken(t, d, agent, auth.PermViewOrders, auth.PermViewProducts, auth.PermViewAudit, auth.PermViewJobs)

	assert.Equal(t, http.StatusOK, send("/api/v1/orders", scoped).Code)
	apiErrorBody(t, send("/api/v1/orders", unscoped), http.StatusForbidden)
	apiErrorBody(t, send("/api/v1/orders", roleless), http.StatusForbidden)
	for _, path := range []string{"/api/v1/orders", "/api/v1/fulfillment", "/api/v1/fulfillment/load-list", "/api/v1/products", "/api/v1/audit"} {
		w := send(path, agentTok)
		assert.Equal(t, http.StatusOK, w.Code, "the agent reads %s: %s", path, w.Body.String())
	}
	// The test database has no River tables, so past the gate is all this
	// can show for the dead-job list.
	assert.NotEqual(t, http.StatusForbidden, send("/api/v1/jobs/dead", agentTok).Code, "the agent reads dead jobs")
	apiErrorBody(t, send("/api/v1/jobs/dead", roleless), http.StatusForbidden)
}

// A demotion narrows a live token at once: the owner's role is read on every
// request, not when the token was made.
func TestAPI_DemotionNarrowsALiveToken(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	member := commitStaff(t, domain.StaffRoleAdmin)
	_, raw := scopedToken(t, d, member, auth.PermViewAudit)
	send := func() int {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, apiRequest(http.MethodGet, "/api/v1/audit", raw))
		return w.Code
	}
	require.Equal(t, http.StatusOK, send())
	_, err := testPool.Exec(context.Background(), `UPDATE staff SET role = 'support' WHERE id = $1`, member.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, send(), "support holds no audit:view")
}

// A token opens the API and nothing else: the admin reads only the session
// cookie, so a bearer token there is no session.
func TestAPI_TokenDoesNotOpenTheAdmin(t *testing.T) {
	d := newAPITestDeps()
	router := NewRouter(d)
	_, raw := scopedToken(t, d, commitStaff(t, domain.StaffRoleAdmin), auth.PermViewOrders)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, apiRequest(http.MethodGet, "/admin/orders", raw))
	assert.Equal(t, http.StatusSeeOther, w.Code, "sent to sign in, as with no session at all")
	assert.Contains(t, w.Header().Get("Location"), "/auth/staff/login")
}

// Every route in the table has a handler, every handler a route, and each
// names a permission some role holds.
func TestAPIRoutes_TableAndHandlersAgree(t *testing.T) {
	handlers := newAPITestDeps().apiHandlers()
	roles := append([]domain.StaffRole{domain.StaffRoleAgent}, allStaffRoles...)
	for _, r := range api.Routes {
		assert.Contains(t, handlers, r.Name, "route %s has no handler", r.Name)
		if r.Perm != "" {
			known := false
			for _, role := range roles {
				known = known || auth.HasPermission(role, r.Perm)
			}
			assert.True(t, known, "%s names %s, which no role holds", r.Name, r.Perm)
		}
	}
	for name := range handlers {
		found := false
		for _, r := range api.Routes {
			found = found || r.Name == name
		}
		assert.True(t, found, "handler %s has no route", name)
	}
}

// The states the API's filters offer are domain's, so a filter never offers
// a value no order can have, nor misses one.
func TestAPIEnums_MatchDomain(t *testing.T) {
	assert.ElementsMatch(t, api.OrderChannels, []string{string(domain.OrderChannelRetail), string(domain.OrderChannelWholesale)})
	assert.ElementsMatch(t, api.ShippingMethods, []string{string(domain.ShippingMethodShipped), string(domain.ShippingMethodLocalDelivery), string(domain.ShippingMethodPickup)})
	assert.ElementsMatch(t, api.ProductStatuses, []string{string(domain.ProductStatusDraft), string(domain.ProductStatusActive), string(domain.ProductStatusArchived)})
	for _, v := range api.FulfillmentViews {
		assert.Equal(t, v, normalizeFulfillmentView(v), "%s is a queue view", v)
	}
	assert.ElementsMatch(t, api.OrderStatuses, []string{
		string(domain.OrderStatusPending), string(domain.OrderStatusConfirmed), string(domain.OrderStatusProcessing),
		string(domain.OrderStatusOnHold), string(domain.OrderStatusComplete), string(domain.OrderStatusCancelled),
		string(domain.OrderStatusRefunded),
	})
	assert.ElementsMatch(t, api.PaymentStatuses, []string{
		string(domain.PaymentStatusAwaiting), string(domain.PaymentStatusAuthorized), string(domain.PaymentStatusCaptured),
		string(domain.PaymentStatusPartial), string(domain.PaymentStatusRefunded), string(domain.PaymentStatusFailed),
		string(domain.PaymentStatusVoided), string(domain.PaymentStatusPendingInvoice), string(domain.PaymentStatusInvoiced),
		string(domain.PaymentStatusPartiallyPaid), string(domain.PaymentStatusOverdue),
	})
	assert.ElementsMatch(t, api.FulfillmentStatuses, []string{
		string(domain.FulfillmentStatusUnfulfilled), string(domain.FulfillmentStatusPartiallyFulfilled),
		string(domain.FulfillmentStatusFulfilled), string(domain.FulfillmentStatusReadyForPickup),
		string(domain.FulfillmentStatusPartiallyShipped), string(domain.FulfillmentStatusShipped),
		string(domain.FulfillmentStatusPartiallyDelivered), string(domain.FulfillmentStatusDelivered),
		string(domain.FulfillmentStatusReturned),
	})
}

// The storefront's customer session is not read under /api/v1/: the API has
// no customers, and a stray cookie must cost nothing.
func TestOptionalCustomerSession_SkipsTheAPI(t *testing.T) {
	d := &Deps{} // no services: reading the session would panic
	reached := false
	h := d.optionalCustomerSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	r := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
	r.AddCookie(&http.Cookie{Name: customerCookieName, Value: uuid.NewString()})
	h.ServeHTTP(httptest.NewRecorder(), r.WithContext(domain.WithAPIRequest(r.Context())))
	assert.True(t, reached)
}
