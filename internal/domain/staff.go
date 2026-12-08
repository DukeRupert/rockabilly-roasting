package domain

import (
	"time"

	"github.com/google/uuid"
)

// StaffRole represents the role assigned to a staff member.
type StaffRole string

const (
	StaffRoleAdmin       StaffRole = "admin"
	StaffRoleFulfillment StaffRole = "fulfillment"
	StaffRoleFinance     StaffRole = "finance"
	StaffRoleCatalog     StaffRole = "catalog"
	StaffRoleSupport     StaffRole = "support"
	// StaffRoleAgent is a program, not a person: the shop computer's Claude
	// agent. It acts only through API tokens and can never sign in to the
	// admin (StaffLogin, the invite flow and requireStaffSession refuse it).
	StaffRoleAgent StaffRole = "agent"
	// StaffRoleViewer is a person who looks and never changes anything, such
	// as marketing. It reads orders, customers, the catalog, reports and the
	// audit log, and the admin refuses every write it sends (see IsReadOnly).
	StaffRoleViewer StaffRole = "viewer"
)

// IsAgent reports whether the role is the program-only agent role.
func (r StaffRole) IsAgent() bool {
	return r == StaffRoleAgent
}

// IsReadOnly reports whether the role may change nothing in the admin. Its
// permissions alone can't promise that: many admin write routes (catalog,
// subscriptions, discounts, price lists, wholesale accounts, invoices) check
// no permission at all, so the admin refuses every POST from a read-only role
// where those routes are mounted, and the API refuses its write routes
// (web.refuseReadOnly). Signing out is mounted apart and still works.
func (r StaffRole) IsReadOnly() bool {
	return r == StaffRoleViewer
}

// CanManageStaff reports whether the role may access staff (team) management.
// This mirrors the PermManageStaff grant in platform/auth.rolePermissions — that
// map is the enforcement source of truth (the requirePermission middleware). This
// helper exists only so the UI layer (which may import domain but not
// platform/auth) can hide the Team nav affordance for non-managers; keep the two
// in sync if the permission is reassigned.
func (r StaffRole) CanManageStaff() bool {
	return r == StaffRoleAdmin
}

// CanManageSystem reports whether the role may reach the operator-level pages:
// failed background jobs and the Settings section. Admin only — retrying a job
// re-runs real work including sending mail, dismissing one throws that work
// away permanently, and a settings change moves the rules under every order at
// once. Mirrors the PermManageSystem grant in
// platform/auth.rolePermissions, which is the enforcement source of truth; this
// helper exists so the UI layer can hide the affordances. Keep the two in sync.
func (r StaffRole) CanManageSystem() bool {
	return r == StaffRoleAdmin
}

// Valid reports whether the role is one of the known staff roles.
func (r StaffRole) Valid() bool {
	switch r {
	case StaffRoleAdmin, StaffRoleFulfillment, StaffRoleFinance, StaffRoleCatalog, StaffRoleSupport, StaffRoleAgent, StaffRoleViewer:
		return true
	default:
		return false
	}
}

// Staff represents an internal staff member.
type Staff struct {
	ID           uuid.UUID
	Email        string
	Name         string
	PasswordHash string
	Role         StaffRole
	IsActive     bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}
