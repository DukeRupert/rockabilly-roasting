package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/platform/sessions"
	"github.com/dukerupert/hiri/internal/store"
)

var allRoles = []domain.StaffRole{
	domain.StaffRoleAdmin, domain.StaffRoleFulfillment, domain.StaffRoleFinance,
	domain.StaffRoleCatalog, domain.StaffRoleSupport,
}

// signInStaff commits a staff member with role and signs them in, returning
// the session cookie's value.
func signInStaff(t *testing.T, d *Deps, role domain.StaffRole) string {
	t.Helper()
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)
	require.NoError(t, err)
	email := "gate-" + uuid.NewString()[:8] + "@example.com"
	var id uuid.UUID
	require.NoError(t, testPool.QueryRow(ctx, `INSERT INTO staff (email, name, password_hash, role, is_active)
		VALUES ($1, $2, $3, $4, true) RETURNING id`, email, string(role)+" tester", string(hash), string(role)).Scan(&id))
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, `DELETE FROM sessions WHERE actor_id = $1`, id)
		_, _ = testPool.Exec(ctx, `DELETE FROM audit_log WHERE actor_id = $1`, id)
		_, _ = testPool.Exec(ctx, `DELETE FROM staff WHERE id = $1`, id)
	})
	var raw string
	require.NoError(t, store.Tx(ctx, testPool, func(tx pgx.Tx) error {
		var err error
		_, raw, err = d.AuthService.StaffLogin(ctx, tx, email, "correct horse", nil, nil)
		return err
	}))
	return raw
}

func newAdminGateDeps() *Deps {
	d := newTestDeps()
	reg := metrics.NewRegistry()
	writer := audit.NewAuditWriter()
	d.Metrics = reg
	d.AuthService = app.NewAuthService(store.NewStaffStore(), store.NewCustomerStore(), store.NewCustomerUserStore(),
		store.NewMagicLinkStore(), store.NewStaffInviteTokenStore(), store.NewCustomerUserInviteTokenStore(),
		sessions.NewManager(store.NewSessionStore()), writer, reg)
	d.ModuleService = app.NewModuleService(store.NewModuleStore(), writer)
	d.AuditQueryService = app.NewAuditQueryService(store.NewAuditStore())
	d.RateLimiter = ratelimit.NewLimiter(ratelimit.NewMemoryStore(time.Minute))
	d.MerchantTZ = time.UTC
	return d
}

// The audit log page opens for admin and finance and refuses the other
// roles. Each role signs in for real and asks through the whole router, so
// this fails if the route is registered without its gate.
func TestAdminAudit_OnlyAdminAndFinance(t *testing.T) {
	d := newAdminGateDeps()
	router := NewRouter(d)
	for _, role := range allRoles {
		cookie := signInStaff(t, d, role)
		r := httptest.NewRequest(http.MethodGet, "/admin/audit", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookie})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if role == domain.StaffRoleAdmin || role == domain.StaffRoleFinance {
			assert.Equal(t, http.StatusOK, w.Code, "%s opens the audit log", role)
		} else {
			assert.Equal(t, http.StatusForbidden, w.Code, "%s is refused the audit log", role)
		}
	}
}

// The UI's role helper hides the links to the audit log; it must agree with
// the grant the route enforces, role by role.
func TestCanViewAudit_MatchesTheGrant(t *testing.T) {
	for _, role := range allRoles {
		assert.Equal(t, auth.HasPermission(role, auth.PermViewAudit), role.CanViewAudit(), role)
	}
}
