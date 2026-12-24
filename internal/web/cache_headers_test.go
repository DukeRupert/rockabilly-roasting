package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/platform/sessions"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// customerSessionToken commits a customer session and returns the cookie value.
func customerSessionToken(t *testing.T, customerID uuid.UUID) string {
	t.Helper()
	token := "cache-test-" + uuid.NewString()
	sum := sha256.Sum256([]byte(token))
	_, err := testPool.Exec(context.Background(), `INSERT INTO sessions (id, actor_type, actor_id, token_hash, ip_address, user_agent, expires_at)
		VALUES ($1, 'customer', $2, $3, '127.0.0.1', 'test', now() + interval '1 hour')`,
		uuid.New(), customerID, hex.EncodeToString(sum[:]))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM sessions WHERE actor_id = $1`, customerID)
	})
	return token
}

// commitCustomer commits a customer, optionally an approved wholesale one.
func commitCustomer(t *testing.T, wholesale bool) *domain.Customer {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	c := testutil.CreateCustomer(t, tx)
	if wholesale {
		_, err = tx.Exec(ctx, `UPDATE customers SET account_type = 'wholesale', wholesale_status = 'approved',
			company_name = 'Cache Test Diner' WHERE id = $1`, c.ID)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit(ctx))
	return c
}

// Authenticated pages must not be cached. The earlier version of this test
// wrapped a handler in requireCustomerSession and asked about /account/orders,
// a path that never passes through that middleware; the retail account pages
// and the whole wholesale portal were uncovered and went out cacheable. This one
// drives the real router, so whatever is mounted on the path is what is tested.
//
// The headers must also ride the redirects: a login redirect is not worth
// caching either, and http.Redirect writes the header block, so a Set after it
// is lost.
func TestAuthenticatedResponsesAreNotCacheable(t *testing.T) {
	d := newAdminGateDeps()
	reg := metrics.NewRegistry()
	d.AuthService = app.NewAuthService(store.NewStaffStore(), store.NewCustomerStore(), store.NewCustomerUserStore(),
		store.NewMagicLinkStore(), store.NewStaffInviteTokenStore(), store.NewCustomerUserInviteTokenStore(),
		sessions.NewManager(store.NewSessionStore()), audit.NewAuditWriter(), reg)
	d.Metrics = reg
	// The portal's landing page reads the quick-order catalog.
	d.WholesaleService = app.NewWholesaleService(store.NewCustomerStore(), store.NewCustomerUserStore(), store.NewCatalogStore(),
		store.NewOrderStore(nil), store.NewCartStore(), audit.NewAuditWriter(), reg)
	d.RateLimiter = ratelimit.NewLimiter(ratelimit.NewMemoryStore(time.Minute))
	router := NewRouter(d)

	retail := customerSessionToken(t, commitCustomer(t, false).ID)
	wholesale := customerSessionToken(t, commitCustomer(t, true).ID)
	staff := signInStaff(t, d, domain.StaffRoleAdmin)

	customerCookie := func(v string) *http.Cookie { return &http.Cookie{Name: customerCookieName, Value: v} }

	for _, tc := range []struct {
		name     string
		path     string
		cookie   *http.Cookie
		redirect string // wanted Location prefix; empty means the page itself
	}{
		{"retail signed in", "/account/orders", customerCookie(retail), ""},
		{"retail signed out", "/account/orders", nil, "/account/login"},
		{"retail stale cookie", "/account/orders", customerCookie("not-a-session"), "/account/login"},
		{"wholesale on retail page", "/account/orders", customerCookie(wholesale), "/wholesale/portal"},
		{"wholesale signed in", "/wholesale/portal", customerCookie(wholesale), ""},
		{"wholesale signed out", "/wholesale/portal", nil, "/wholesale/login"},
		{"staff signed in", "/admin/audit", &http.Cookie{Name: sessionCookieName, Value: staff}, ""},
		{"staff signed out", "/admin/audit", nil, "/auth/staff/login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.cookie != nil {
				r.AddCookie(tc.cookie)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)

			if tc.redirect != "" {
				require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
				assert.Contains(t, w.Header().Get("Location"), tc.redirect)
			} else {
				assert.NotEqual(t, http.StatusSeeOther, w.Code, "the page should have been reached, not bounced")
			}
			assert.Equal(t, "no-cache, no-store, must-revalidate", w.Header().Get("Cache-Control"),
				"order history, addresses and shop settings must never be stored by a cache")
			assert.Equal(t, "no-cache", w.Header().Get("Pragma"))
		})
	}
}
