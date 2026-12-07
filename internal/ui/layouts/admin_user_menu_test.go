package layouts

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// The user menu lists the audit log only for the roles the page lets in
// (domain.StaffRole.CanViewAudit); a link that answers 403 is worse than none.
func TestAdminUserMenu_AuditLogOnlyForThoseWhoCanOpenIt(t *testing.T) {
	for _, role := range []domain.StaffRole{
		domain.StaffRoleAdmin, domain.StaffRoleFulfillment, domain.StaffRoleFinance,
		domain.StaffRoleCatalog, domain.StaffRoleSupport,
	} {
		var buf bytes.Buffer
		require.NoError(t, adminUserFooter(AdminProps{StaffName: "Tester", StaffRole: string(role)}).Render(context.Background(), &buf))
		if role.CanViewAudit() {
			assert.Contains(t, buf.String(), `href="/admin/audit"`, role)
		} else {
			assert.NotContains(t, buf.String(), `href="/admin/audit"`, role)
		}
	}
}
