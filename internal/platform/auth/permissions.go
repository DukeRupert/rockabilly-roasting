package auth

import (
	"slices"

	"github.com/dukerupert/hiri/internal/domain"
)

// Permission constants.
const (
	PermViewOrders        = "orders:view"
	PermUpdateFulfillment = "orders:fulfill"
	PermIssueRefunds      = "orders:refund"
	PermViewReports       = "reports:view"
	PermManageProducts    = "products:write"
	PermManagePricing     = "pricing:write"
	PermViewCustomers     = "customers:view"
	PermEditCustomers     = "customers:write"
	PermManageStaff       = "staff:write"
	PermCreateDraftOrders = "orders:draft"
	PermManageInventory   = "inventory:write"
	// PermManageSystem covers operator-level plumbing that is not any one
	// department's job — background job health, and the whole Settings
	// section. Admin only, and both halves of the job page earn that: a
	// retried job can send customer mail or move money, a dismissed one
	// destroys queued work with no undo, and a settings change moves the rules
	// under every order at once (the flat rate, the delivery schedule, the
	// QuickBooks connection wholesale invoicing runs through).
	PermManageSystem = "system:write"

	// Equipment service. Gated twice over: these only matter on an instance
	// that has switched the equipment_service module on, and requireModule
	// runs before the permission check, so on a shop that does not service
	// machines these grants never come up at all.
	PermViewService  = "service:view"
	PermWriteService = "service:write"

	// PermViewAudit is the audit log page: who did what across the whole
	// shop (refunds and payments, staff changes, settings), without any
	// entry's details. Every staff role holds it, as the shop decided on
	// 2026-12-07; it is a grant of its own so a new role is not let in by
	// default, and so taking it from a role is one line here. The API's
	// audit.list reads it too.
	// The activity timelines on order, customer and product pages are not
	// this page, and stay with those pages' own grants.
	PermViewAudit = "audit:view"

	// Read-only grants the JSON API needs that the admin pages never asked
	// for by name. Reading the catalog was open to all staff and the
	// failed-job list was folded into system:write; a token has to be scoped
	// to something, so each read has its own string. Retrying or dismissing a
	// job stays system:write.
	PermViewProducts = "products:view"
	PermViewJobs     = "jobs:view"

	// QuickBooks invoicing for wholesale orders: reading where each order's
	// invoice stands (invoices:view), and settling it (invoices:sync): today,
	// marking an order paid through the API on an invoice the caller found
	// paid in QuickBooks. The admin's own Mark paid button is gated on
	// orders:fulfill or orders:refund instead (#101).
	PermViewInvoices = "invoices:view"
	PermSyncInvoices = "invoices:sync"
)

// rolePermissions maps each staff role to its allowed permissions.
var rolePermissions = map[domain.StaffRole][]string{
	domain.StaffRoleAdmin: {
		PermViewOrders, PermUpdateFulfillment, PermIssueRefunds,
		PermViewReports, PermManageProducts, PermManagePricing,
		PermViewCustomers, PermEditCustomers, PermManageStaff,
		PermCreateDraftOrders, PermManageInventory, PermManageSystem,
		PermViewService, PermWriteService,
		PermViewProducts, PermViewAudit, PermViewJobs, PermViewInvoices, PermSyncInvoices,
	},
	// The tech who services the espresso machine is nearly always the person
	// already driving the van, so fulfillment gets service work outright.
	domain.StaffRoleFulfillment: {
		PermViewOrders, PermUpdateFulfillment, PermManageInventory,
		PermViewService, PermWriteService, PermViewAudit,
	},
	// Finance reads the hours and the part costs; it does not edit repair
	// records. Read-only is the whole grant.
	domain.StaffRoleFinance: {
		PermViewOrders, PermIssueRefunds, PermViewReports, PermManagePricing,
		PermViewService,
		PermViewAudit, PermViewInvoices, PermSyncInvoices,
	},
	domain.StaffRoleCatalog: {
		PermManageProducts, PermManagePricing, PermManageInventory, PermViewAudit,
		PermViewProducts, // reading the catalog it edits, through the API
	},
	// Support fields the "we lost access to our shop inbox" calls, so they hold
	// customers:write. Today that gates exactly one route — changing a
	// customer's sign-in address — and every use of it lands in the audit log
	// with the staff member's name against customer.email_updated. Before
	// hanging a second route off customers:write, re-check that support should
	// have it too; this grant was made for the email case specifically.
	// Support takes the 6am "the machine is down" call. Someone who can read a
	// ticket but not log the call they just took is no use, so this is write
	// as well as view.
	domain.StaffRoleSupport: {
		PermViewOrders, PermViewCustomers, PermEditCustomers, PermCreateDraftOrders,
		PermViewService, PermWriteService, PermViewAudit,
	},
	// Someone who only looks, such as marketing: orders, customers, the
	// catalog, sales reports, the audit log and service records. These grants
	// are not enough on their own: many admin writes check no permission, and
	// orders:view opens the order's internal note. So a read-only role is
	// refused every admin and API write by role (domain.StaffRole.IsReadOnly).
	domain.StaffRoleViewer: {
		PermViewOrders, PermViewCustomers, PermViewProducts, PermViewReports,
		PermViewAudit, PermViewService,
	},
	// The shop computer's Claude agent: it helps staff through the day's
	// orders and keeps wholesale invoicing honest. It reads orders, the
	// catalog, the audit log and failed jobs; moves orders through
	// fulfillment; and marks a wholesale order paid on an invoice it checked
	// in QuickBooks itself (invoices:sync). No refunds, cancels, catalog or
	// customer edits, and no job retries.
	//
	// In the admin, orders:fulfill opens every fulfillment action: status
	// changes and their reverts, shipping method and address, picks, rates,
	// labels and shipment refunds, route planning, and mark-paid (which
	// orders:refund opens too). The agent reaches none of the admin, since it cannot sign in;
	// it acts only through /api/v1, where each route is mounted on purpose.
	// An API route added under orders:fulfill is a grant to the agent; decide
	// it as one.
	domain.StaffRoleAgent: {
		PermViewOrders, PermUpdateFulfillment,
		PermViewProducts, PermViewAudit, PermViewJobs,
		PermViewInvoices, PermSyncInvoices,
	},
}

// PermissionsFor is every permission role holds, sorted: what a token made
// by a member of that role may be scoped to.
func PermissionsFor(role domain.StaffRole) []string {
	return slices.Sorted(slices.Values(rolePermissions[role]))
}

// HasPermission checks whether a staff role has a given permission.
func HasPermission(role domain.StaffRole, perm string) bool {
	perms, ok := rolePermissions[role]
	if !ok {
		return false
	}
	for _, p := range perms {
		if p == perm {
			return true
		}
	}
	return false
}
