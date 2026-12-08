package api

import (
	"net/http"
	"time"
)

// The order's fulfillment steps, as the admin's order page and fulfillment
// queue take them, each refused when the admin would not offer it (a
// cancelled or refunded order, the wrong step for its shipping method:
// domain.Order's Can* rules). Payment is the one place they part: fulfill,
// ready for pickup and out for delivery refuse an unpaid order unless the
// body says allow_unpaid (unpaidParam), and with it fulfill also takes a
// wholesale order on terms, which the admin never fulfills. Each says in its
// summary whether it emails the customer:
// those emails are queued in the write's transaction, so a dry run sends
// nothing. Refunds, cancellations, labels and address changes stay in the
// admin.
var orderWriteRoutes = []Route{
	{
		Name: "orders.fulfill", Method: http.MethodPost, Path: "/api/v1/orders/{id}/fulfill",
		Summary: "Mark an unfulfilled order picked and packed. Refused unless the order is paid (payment_status captured). A wholesale order on terms (pending_invoice, invoiced, partially_paid or overdue) goes ahead only with allow_unpaid; an unpaid retail order is refused either way. Emails no one.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{idParam("order"), unpaidParam},
	},
	{
		Name: "orders.ship", Method: http.MethodPost, Path: "/api/v1/orders/{id}/ship",
		Summary: "Mark a fulfilled carrier order shipped; pickup and local delivery orders are refused (they have their own steps). Buys no label: labels stay in the admin. Emails the customer their tracking number only when the order already has a label with one.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{idParam("order")},
	},
	{
		Name: "orders.ready_for_pickup", Method: http.MethodPost, Path: "/api/v1/orders/{id}/ready-for-pickup",
		Summary: "Mark a pickup order, unfulfilled or fulfilled, ready at the shop. Refused unless the order is paid (payment_status captured), or allow_unpaid is sent. EMAILS THE CUSTOMER that it is ready (unless it is a guest order, with no account to email). There is no undo here.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{idParam("order"), unpaidParam},
	},
	{
		Name: "orders.picked_up", Method: http.MethodPost, Path: "/api/v1/orders/{id}/picked-up",
		Summary: "Mark a ready-for-pickup order collected by the customer. Emails no one. There is no undo here.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{idParam("order")},
	},
	{
		Name: "orders.out_for_delivery", Method: http.MethodPost, Path: "/api/v1/orders/{id}/out-for-delivery",
		Summary: "Mark a local delivery order, unfulfilled or fulfilled, out with the driver. Refused unless the order is paid (payment_status captured), or allow_unpaid is sent. EMAILS THE CUSTOMER that it is on its way (unless it is a guest order, with no account to email). orders.revert_shipment undoes the step, but not the email.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{idParam("order"), unpaidParam},
	},
	{
		Name: "orders.revert_fulfillment", Method: http.MethodPost, Path: "/api/v1/orders/{id}/revert-fulfillment",
		Summary: "Undo orders.fulfill: back to unfulfilled. Emails no one.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{idParam("order")},
	},
	{
		Name: "orders.revert_shipment", Method: http.MethodPost, Path: "/api/v1/orders/{id}/revert-shipment",
		Summary: "Undo orders.ship or orders.out_for_delivery, which both leave the order shipped: back to fulfilled. Emails no one, and does not stop an email the step queued: it still goes. Ready for pickup has no undo here.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{idParam("order")},
	},
	{
		Name: "orders.note", Method: http.MethodPost, Path: "/api/v1/orders/{id}/note",
		Summary: "Set the order's internal note, which staff see and the customer does not. It replaces the note: read it with orders.get first to add to it. \"\" clears it. Emails no one.",
		Perm:    "orders:view", Write: true, DryRun: true,
		Params: []Param{
			idParam("order"),
			{Name: "internal_note", In: "body", Type: "string", Required: true, Help: "the whole note; \"\" clears it"},
		},
	},
	{
		Name: "orders.mark_paid", Method: http.MethodPost, Path: "/api/v1/orders/{id}/mark-paid",
		Summary: "Mark a wholesale order paid, once you have checked in QuickBooks that its invoice is paid in full. Hiri does not look at QuickBooks: it takes your word, and records the invoice number you cite in the audit log. " +
			"Only an open wholesale order awaiting payment can be marked: payment_status invoiced, overdue or partially_paid, or pending_invoice when Hiri has not raised a QuickBooks invoice for it (orders.get's invoice.qb_invoice_id is null). Anything else is refused, a paid order included, so a retry does not email twice. " +
			"send_confirmation true EMAILS THE CUSTOMER a payment confirmation (unless it is a guest order); false emails no one. There is no undo here.",
		Perm: "invoices:sync", Write: true, DryRun: true,
		Params: []Param{
			idParam("order"),
			{Name: "qb_invoice_number", In: "body", Type: "string", Required: true, Help: "the QuickBooks invoice number you found paid, as QuickBooks shows it"},
			{Name: "send_confirmation", In: "body", Type: "boolean", Required: true, Help: "true to email the customer a payment confirmation"},
		},
	},
	{
		Name: "orders.picks", Method: http.MethodGet, Path: "/api/v1/orders/{id}/picks",
		Summary: "The order's dealer's choice lines: how many bags each needs, what is saved or suggested, and the coffees allowed.",
		Perm:    "orders:view",
		Params:  []Param{idParam("order")},
	},
	{
		Name: "orders.save_picks", Method: http.MethodPost, Path: "/api/v1/orders/{id}/line-items/{line_item_id}/picks",
		Summary: "Save the coffees for one dealer's choice line: exactly as many as the line needs, each one of its allowed options. Emails no one.",
		Perm:    "orders:fulfill", Write: true, DryRun: true,
		Params: []Param{
			idParam("order"),
			{Name: "line_item_id", In: "path", Type: "string", Required: true, Help: "the dealer's choice line, from orders.picks"},
			{Name: "product_ids", In: "body", Type: "array", Items: "string", Required: true, Help: "one coffee's product id per bag, in order"},
		},
	},
}

// unpaidParam is the optional body field that lets a step go ahead on an
// unpaid order. The audit row records that it did.
var unpaidParam = Param{
	Name: "allow_unpaid", In: "body", Type: "boolean",
	Help: "true only when a person has told you to go ahead though the order is not paid",
}

// OrderStepRequest is the optional body of orders.fulfill,
// orders.ready_for_pickup and orders.out_for_delivery. No body, or false,
// refuses an unpaid order.
type OrderStepRequest struct {
	AllowUnpaid bool `json:"allow_unpaid"`
}

// OrderChange is the answer to a write that changes an order: the order as
// it now is, or in a dry run as it would be.
type OrderChange struct {
	Order Order `json:"order"`
}

func (OrderChange) apiResult() {}

// OrderNoteRequest is orders.note's body. InternalNote is required: a body
// without it is refused rather than read as "clear the note".
type OrderNoteRequest struct {
	InternalNote *string `json:"internal_note"`
}

// OrderMarkPaidRequest is orders.mark_paid's body. Both fields are
// required: the invoice is the agent's evidence, and whether the customer is
// emailed is never a default.
type OrderMarkPaidRequest struct {
	QBInvoiceNumber  *string `json:"qb_invoice_number"`
	SendConfirmation *bool   `json:"send_confirmation"`
}

// MaxQBInvoiceNumberLen is QuickBooks' DocNumber limit.
const MaxQBInvoiceNumberLen = 21

// OrderPicksRequest is orders.save_picks's body.
type OrderPicksRequest struct {
	ProductIDs []string `json:"product_ids"`
}

// OrderPicks is orders.picks, and orders.save_picks's answer: every dealer's
// choice line on the order.
type OrderPicks struct {
	OrderID string     `json:"order_id"`
	Lines   []PickLine `json:"lines"`
}

func (OrderPicks) apiResult() {}

// PickLine is one dealer's choice line.
type PickLine struct {
	LineItemID string `json:"line_item_id"`
	// Required is how many bags the line holds: the pack's count times the
	// quantity ordered. orders.save_picks takes exactly this many.
	Required     int  `json:"required"`
	ExcludeDecaf bool `json:"exclude_decaf"`
	// Confirmed is true once staff saved a full set; until then Selected is
	// the shop's suggestion.
	Confirmed bool `json:"confirmed"`
	// Selected is a product id per bag; "" where there is nothing to suggest.
	Selected  []string     `json:"selected"`
	Suggested []string     `json:"suggested"`
	Options   []PickOption `json:"options"`
	// Previous is what went out in the customer's last dealer's choice
	// order, so the same box isn't sent twice. Null when there is none.
	Previous *PreviousPicks `json:"previous"`
}

// PickOption is a coffee a line may hold.
type PickOption struct {
	ProductID string `json:"product_id"`
	Title     string `json:"title"`
	IsDecaf   bool   `json:"is_decaf"`
}

// PreviousPicks is a customer's last dealer's choice box.
type PreviousPicks struct {
	OrderID     string    `json:"order_id"`
	OrderNumber string    `json:"order_number"`
	PlacedAt    time.Time `json:"placed_at"`
	Titles      []string  `json:"titles"`
}
