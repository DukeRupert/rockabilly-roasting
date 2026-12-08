package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
)

// A viewer changes nothing in the admin. The order's internal note is the
// write a viewer's grants would allow (it needs only orders:view), so it is
// the case that proves the role guard: with the guard gone, this note is
// written. The other two check no permission at all.
func TestAdminViewer_EveryWriteIsRefused(t *testing.T) {
	d := newAdminGateDeps()
	d.OrderService = newWriteTestDeps(t).OrderService
	router := NewRouter(d)
	cookie := signInStaff(t, d, domain.StaffRoleViewer)
	o := orderOf(t, domain.ShippingMethodShipped)

	for _, path := range []string{
		"/admin/orders/" + o.ID.String() + "/internal-note", // orders:view, which a viewer holds
		"/admin/discounts", // no permission check
		"/admin/catalog",   // no permission check
	} {
		form := url.Values{"internal_note": {"viewer wrote this"}, "code": {"VIEWER10"}, "name": {"Viewer made this"}}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		assert.Equal(t, http.StatusForbidden, w.Code, "a viewer's POST %s is refused", path)
	}
	assert.Empty(t, internalNote(t, o.ID), "the viewer wrote no note")
}

// The API refuses a viewer's writes too. A viewer can't be given a token, but
// one made while its owner held another role outlives a demotion to viewer,
// and orders.note needs only orders:view. Reads still work.
func TestAPIViewer_WritesAreRefused(t *testing.T) {
	d := newWriteTestDeps(t)
	wr := newWriter(t, d, auth.PermViewOrders)
	o := orderOf(t, domain.ShippingMethodShipped)
	_, err := testPool.Exec(context.Background(), `UPDATE staff SET role = 'viewer' WHERE id = $1`, wr.staffID)
	require.NoError(t, err)

	apiErrorBody(t, wr.post("/api/v1/orders/"+o.ID.String()+"/note", "v-1", `{"internal_note":"viewer wrote this"}`), http.StatusForbidden)
	assert.Empty(t, internalNote(t, o.ID), "the viewer wrote no note")
	assert.Equal(t, http.StatusOK, wr.get("/api/v1/orders/"+o.ID.String()).Code, "a viewer's token still reads")
}

func internalNote(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var note *string
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT internal_note FROM orders WHERE id = $1`, id).Scan(&note))
	if note == nil {
		return ""
	}
	return *note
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
