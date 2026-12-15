package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/platform/sessions"
	"github.com/dukerupert/hiri/internal/store"
)

// Every action on the subscriptions page ends by saying what it did. The
// action redirects with a fixed key and the subscription it touched; the page
// maps the key to fixed copy and reads any date off the customer's own row.

func postAccountAction(t *testing.T, handler http.HandlerFunc, path string, form url.Values, customer *domain.Customer, pathID uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetPathValue("id", pathID.String())
	r = r.WithContext(auth.WithCustomer(r.Context(), customer))
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func getSubscriptionsPage(t *testing.T, d *Deps, customer *domain.Customer, target string, htmx bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if htmx {
		r.Header.Set("HX-Request", "true")
	}
	r = r.WithContext(auth.WithCustomer(r.Context(), customer))
	w := httptest.NewRecorder()
	d.handleAccountSubscriptions(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return w
}

func TestAccountSubscriptionOutcome_SkipSaysTheNewDate(t *testing.T) {
	d := newAccountBoxDeps(t)
	member := newManageWebFixture(t)

	// The confirm, before: names the date the skip will set.
	page := getSubscriptionsPage(t, d, member.customer, "/account/subscriptions", false).Body.String()
	plan := *member.plan
	preview, ok := d.SubscriptionService.SkipOrderDate(*member.sub, plan, 1, time.Now())
	require.True(t, ok)
	previewText := preview.In(d.MerchantTZ).Format("Jan 2, 2006")
	assert.Contains(t, page, "Your next one ships <strong class=\"text-ink font-special\">"+previewText+"</strong>")

	// The skip: one tap, the existing form, redirected with its outcome.
	w := postAccountAction(t, d.handleAccountSubscriptionSkip, "/account/subscriptions/"+member.sub.ID.String()+"/skip",
		url.Values{"skip_mode": {"intervals"}, "intervals": {"1"}}, member.customer, member.sub.ID)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc := w.Header().Get("Location")
	assert.Equal(t, "/account/subscriptions?done=skipped&sub="+member.sub.ID.String(), loc)

	// The page after: says so, with the same date the confirm quoted.
	after := getSubscriptionsPage(t, d, member.customer, loc, false).Body.String()
	assert.Contains(t, after, `role="status"`)
	assert.Contains(t, after, "Skipped. Next shipment "+previewText+".")
}

func TestAccountSubscriptionOutcome_EachActionRedirectsWithItsKey(t *testing.T) {
	d := newAccountBoxDeps(t)

	t.Run("pause", func(t *testing.T) {
		m := newManageWebFixture(t)
		w := postAccountAction(t, d.handleAccountSubscriptionPause, "/x", url.Values{}, m.customer, m.sub.ID)
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		assert.Equal(t, "/account/subscriptions?done=paused&sub="+m.sub.ID.String(), w.Header().Get("Location"))
		page := getSubscriptionsPage(t, d, m.customer, w.Header().Get("Location"), false).Body.String()
		assert.Contains(t, page, "Paused. Nothing ships until you resume.")
	})

	t.Run("cancel", func(t *testing.T) {
		m := newManageWebFixture(t)
		w := postAccountAction(t, d.handleAccountSubscriptionCancel, "/x", url.Values{}, m.customer, m.sub.ID)
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		assert.Equal(t, "/account/subscriptions?done=cancelled&sub="+m.sub.ID.String(), w.Header().Get("Location"))
	})

	t.Run("retry says nothing when there was nothing to retry", func(t *testing.T) {
		m := newManageWebFixture(t) // active, not past due
		w := postAccountAction(t, d.handleAccountSubscriptionRetry, "/x", url.Values{}, m.customer, m.sub.ID)
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		assert.Equal(t, "/account/subscriptions", w.Header().Get("Location"))
	})
}

// An htmx reload gets a toast in the live region, announced politely, and
// the address bar loses the key so a reload does not say it twice.
func TestAccountSubscriptionOutcome_HTMXGetsAToast(t *testing.T) {
	d := newAccountBoxDeps(t)
	m := newManageWebFixture(t)

	w := getSubscriptionsPage(t, d, m.customer, "/account/subscriptions?done=paused&sub="+m.sub.ID.String(), true)
	body := w.Body.String()
	assert.Contains(t, body, `hx-swap-oob="innerHTML:#toast-container"`)
	assert.Contains(t, body, `role="status"`)
	assert.Contains(t, body, "Paused. Nothing ships until you resume.")
	assert.NotContains(t, body, "data-subscription-notice", "the toast, not the inline line")
	assert.Equal(t, "/account/subscriptions", w.Header().Get("HX-Push-Url"))
	assert.Equal(t, "HX-Request", w.Header().Get("Vary"))

	// No outcome, no toast and no URL rewrite.
	w = getSubscriptionsPage(t, d, m.customer, "/account/subscriptions", true)
	assert.NotContains(t, w.Body.String(), "toast-container")
	assert.Empty(t, w.Header().Get("HX-Push-Url"))
}

// What the browser actually sends after an action: the forms are boosted, so
// htmx follows the redirect as a boosted page load into #main-content, which
// the boostedPages middleware marks and IsHTMX then reports false for. It
// still gets the toast; the line at the top would land out of view.
func TestAccountSubscriptionOutcome_BoostedRedirectGetsAToast(t *testing.T) {
	d := newAccountBoxDeps(t)
	m := newManageWebFixture(t)
	h := boostedPages(http.HandlerFunc(d.handleAccountSubscriptions))

	get := func(extra map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/account/subscriptions?done=paused&sub="+m.sub.ID.String(), nil)
		r.Header.Set("HX-Request", "true")
		for k, v := range extra {
			r.Header.Set(k, v)
		}
		r = r.WithContext(auth.WithCustomer(r.Context(), m.customer))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w
	}

	w := get(map[string]string{"HX-Boosted": "true", "HX-Target": "main-content"})
	body := w.Body.String()
	assert.Contains(t, body, "<title>", "rendered as a boosted page load")
	assert.Contains(t, body, `hx-swap-oob="innerHTML:#toast-container"`)
	assert.Contains(t, body, "Paused. Nothing ships until you resume.")
	assert.NotContains(t, body, "data-subscription-notice")
	assert.Equal(t, "/account/subscriptions", w.Header().Get("HX-Push-Url"))

	// A history restore applies no out-of-band swaps: the line, not a toast.
	w = get(map[string]string{"HX-History-Restore-Request": "true"})
	body = w.Body.String()
	assert.NotContains(t, body, "hx-swap-oob")
	assert.Contains(t, body, "data-subscription-notice")
	assert.Empty(t, w.Header().Get("HX-Push-Url"))
}

// The query string is never the message.
func TestAccountSubscriptionOutcome_IgnoresWhatItDoesNotKnow(t *testing.T) {
	d := newAccountBoxDeps(t)
	m := newManageWebFixture(t)
	other := newManageWebFixture(t)

	page := getSubscriptionsPage(t, d, m.customer, "/account/subscriptions?done="+url.QueryEscape("<b>hacked</b>"), false).Body.String()
	assert.NotContains(t, page, "hacked")
	assert.NotContains(t, page, "data-subscription-notice")

	// Another customer's subscription is not found, so its date is not shown.
	page = getSubscriptionsPage(t, d, m.customer, "/account/subscriptions?done=skipped&sub="+other.sub.ID.String(), false).Body.String()
	assert.Contains(t, page, ">Skipped.</p>")
}

// GET /account/ reaches handleAccountHome through the real router, behind the
// customer sign-in.
func TestAccountHome_IsWiredInTheRouter(t *testing.T) {
	d := newAccountBoxDeps(t)
	reg := metrics.NewRegistry()
	d.Metrics = reg
	d.AuthService = app.NewAuthService(store.NewStaffStore(), store.NewCustomerStore(), store.NewCustomerUserStore(),
		store.NewMagicLinkStore(), store.NewStaffInviteTokenStore(), store.NewCustomerUserInviteTokenStore(),
		sessions.NewManager(store.NewSessionStore()), audit.NewAuditWriter(), reg)
	d.RateLimiter = ratelimit.NewLimiter(ratelimit.NewMemoryStore(time.Minute))
	router := NewRouter(d)

	m := newManageWebFixture(t)
	token := "account-home-" + uuid.NewString()
	sum := sha256.Sum256([]byte(token))
	_, err := testPool.Exec(context.Background(), `INSERT INTO sessions (id, actor_type, actor_id, token_hash, ip_address, user_agent, expires_at)
		VALUES ($1, 'customer', $2, $3, '127.0.0.1', 'test', now() + interval '1 hour')`,
		uuid.New(), m.customer.ID, hex.EncodeToString(sum[:]))
	require.NoError(t, err)

	r := httptest.NewRequest(http.MethodGet, "/account/", nil)
	r.AddCookie(&http.Cookie{Name: customerCookieName, Value: token})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, "/account/subscriptions", w.Header().Get("Location"))
}
