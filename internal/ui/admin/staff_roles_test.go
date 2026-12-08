package admin

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

// The Team page offers the viewer role both when inviting and when changing
// a member's role, and the agent role only when inviting.
func TestStaffRolePicker_OffersViewer(t *testing.T) {
	assert.Contains(t, staffRoles(), domain.StaffRoleViewer)
	assert.Contains(t, inviteRoles(), domain.StaffRoleViewer)
	assert.NotContains(t, staffRoles(), domain.StaffRoleAgent)
	assert.Equal(t, "Viewer (read-only)", staffRoleLabel(domain.StaffRoleViewer))
}
