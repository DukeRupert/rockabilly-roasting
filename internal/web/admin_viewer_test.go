package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
)

// A viewer changes nothing in the admin. These writes check no permission of
// their own, so only the role guard on the write mount stands in the way.
// Each is refused before its handler runs, and nothing is written.
func TestAdminViewer_EveryWriteIsRefused(t *testing.T) {
	d := newAdminGateDeps()
	router := NewRouter(d)
	cookie := signInStaff(t, d, domain.StaffRoleViewer)

	var before int
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT count(*) FROM discounts`).Scan(&before))

	for _, path := range []string{
		"/admin/discounts", // no permission check
		"/admin/catalog",   // no permission check
		"/admin/subscriptions/00000000-0000-0000-0000-000000000000/cancel", // no permission check
		"/admin/wholesale/00000000-0000-0000-0000-000000000000/approve",    // no permission check
		"/admin/orders/00000000-0000-0000-0000-000000000000/note",          // orders:view, which a viewer holds
		"/admin/staff", // staff:write
	} {
		form := url.Values{"code": {"VIEWER10"}, "name": {"Viewer made this"}}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		assert.Equal(t, http.StatusForbidden, w.Code, "a viewer's POST %s is refused", path)
	}

	var after int
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT count(*) FROM discounts`).Scan(&after))
	assert.Equal(t, before, after, "no discount was created")
}

// Signing out is mounted apart from the admin's writes, so a viewer can still
// do it, and the session ends.
func TestAdminViewer_CanSignOut(t *testing.T) {
	d := newAdminGateDeps()
	router := NewRouter(d)
	cookie := signInStaff(t, d, domain.StaffRoleViewer)

	r := httptest.NewRequest(http.MethodPost, "/auth/staff/logout", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	assert.NotEqual(t, http.StatusForbidden, w.Code, "sign-out is not refused")

	r = httptest.NewRequest(http.MethodGet, "/admin/audit", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
	w = httptest.NewRecorder()
	router.ServeHTTP(w, r)
	assert.NotEqual(t, http.StatusOK, w.Code, "the session is gone after sign-out")
}

// The guard refuses only read-only roles: every other role's writes go on to
// their handler, where their own permission checks (if any) apply.
func TestRefuseReadOnly_OnlyTheViewer(t *testing.T) {
	reached := false
	h := refuseReadOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, role := range []domain.StaffRole{
		domain.StaffRoleAdmin, domain.StaffRoleFulfillment, domain.StaffRoleFinance,
		domain.StaffRoleCatalog, domain.StaffRoleSupport, domain.StaffRoleViewer,
	} {
		reached = false
		r := httptest.NewRequest(http.MethodPost, "/admin/discounts", nil)
		r = r.WithContext(auth.WithStaff(r.Context(), &domain.Staff{Role: role}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if role == domain.StaffRoleViewer {
			assert.False(t, reached, "a viewer's write never reaches the handler")
			assert.Equal(t, http.StatusForbidden, w.Code)
		} else {
			assert.True(t, reached, "%s's write reaches the handler", role)
		}
	}
}

// A viewer's grants are all reads: it sees orders, customers, the catalog,
// reports, the audit log and service records, and holds no write grant.
func TestViewerGrants_ReadsOnly(t *testing.T) {
	assert.Equal(t, []string{
		auth.PermViewAudit, auth.PermViewCustomers, auth.PermViewOrders,
		auth.PermViewProducts, auth.PermViewReports, auth.PermViewService,
	}, auth.PermissionsFor(domain.StaffRoleViewer))
}
