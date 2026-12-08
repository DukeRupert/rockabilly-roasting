package api

import (
	"net/http"
	"time"
)

var orderRoutes = []Route{
	{
		Name: "orders.list", Method: http.MethodGet, Path: "/api/v1/orders",
		Summary: "Orders, newest placed first.", Perm: "orders:view",
		Params: listParams(
			Param{Name: "channel", In: "query", Type: "string", Enum: OrderChannels, Help: "retail or wholesale; both when left out"},
			Param{Name: "status", In: "query", Type: "string", Enum: OrderStatuses},
			Param{Name: "payment_status", In: "query", Type: "string", Enum: PaymentStatuses},
			Param{Name: "fulfillment_status", In: "query", Type: "string", Enum: FulfillmentStatuses},
			Param{Name: "shipping_method", In: "query", Type: "string", Enum: ShippingMethods},
			Param{Name: "customer_id", In: "query", Type: "string", Help: "only this customer's orders"},
			Param{Name: "search", In: "query", Type: "string", Help: "order number, or the customer's name or email"},
		),
	},
	{
		Name: "orders.get", Method: http.MethodGet, Path: "/api/v1/orders/{id}",
		Summary: "One order, with its customer, lines, adjustments, shipments and QuickBooks invoice.", Perm: "orders:view",
		Params: []Param{idParam("order")},
	},
}

// The order states a filter takes. web's tests hold them to domain's.
var (
	OrderChannels   = []string{"retail", "wholesale"}
	OrderStatuses   = []string{"pending", "confirmed", "processing", "on_hold", "complete", "cancelled", "refunded"}
	PaymentStatuses = []string{"awaiting", "authorized", "captured", "partial", "refunded", "failed", "voided",
		"pending_invoice", "invoiced", "partially_paid", "overdue"}
	FulfillmentStatuses = []string{"unfulfilled", "partially_fulfilled", "fulfilled", "ready_for_pickup",
		"partially_shipped", "shipped", "partially_delivered", "delivered", "returned"}
	ShippingMethods = []string{"shipped", "local_delivery", "pickup"}
)

// OrderSummary is an order in a list. Money is integer cents in Currency;
// times are UTC.
type OrderSummary struct {
	ID                string    `json:"id"`
	Number            string    `json:"number"`
	Channel           string    `json:"channel"`
	CustomerID        *string   `json:"customer_id"`
	CustomerName      string    `json:"customer_name"`
	Status            string    `json:"status"`
	PaymentStatus     string    `json:"payment_status"`
	FulfillmentStatus string    `json:"fulfillment_status"`
	ShippingMethod    string    `json:"shipping_method"`
	Currency          string    `json:"currency"`
	SubtotalCents     int       `json:"subtotal_cents"`
	DiscountCents     int       `json:"discount_cents"`
	ShippingCents     int       `json:"shipping_cents"`
	TaxCents          int       `json:"tax_cents"`
	TotalCents        int       `json:"total_cents"`
	PlacedAt          time.Time `json:"placed_at"`
}

// Order is one order in full.
type Order struct {
	OrderSummary
	Customer              *OrderCustomer `json:"customer"`
	SubscriptionID        *string        `json:"subscription_id"`
	CustomerPONumber      *string        `json:"customer_po_number"`
	TaxExempt             bool           `json:"tax_exempt"`
	Notes                 *string        `json:"notes"`
	InternalNote          *string        `json:"internal_note"`
	RequestedDeliveryDate *time.Time     `json:"requested_delivery_date"`
	// ScheduledDeliveryDate is the delivery run's calendar day, YYYY-MM-DD:
	// a date, not an instant, so never shift it into a time zone.
	ScheduledDeliveryDate *string `json:"scheduled_delivery_date"`
	// Invoice is the order's QuickBooks invoice: set for a wholesale order
	// that has one, or is billed on terms and waiting for one; nil
	// otherwise.
	Invoice     *OrderInvoice `json:"invoice"`
	LineItems   []LineItem    `json:"line_items"`
	Adjustments []Adjustment  `json:"adjustments"`
	Shipments   []Shipment    `json:"shipments"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
}

// OrderCustomer is who placed an order.
type OrderCustomer struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Email       string  `json:"email"`
	AccountType string  `json:"account_type"`
	CompanyName *string `json:"company_name"`
	// PaymentTermsDays is the NET terms an invoice is due in; nil for an
	// account that pays at checkout.
	PaymentTermsDays *int `json:"payment_terms_days"`
}

// OrderInvoice is the QuickBooks side of a wholesale order. QBInvoiceID,
// Number and SyncedAt are nil until the invoice has been created in
// QuickBooks. DueDate is the calendar day the terms fall due, YYYY-MM-DD in
// the shop's time zone, while the order is billed on terms (payment status
// pending_invoice, invoiced, partially_paid or overdue); nil otherwise, as
// the admin's order page shows it.
type OrderInvoice struct {
	QBInvoiceID *string    `json:"qb_invoice_id"`
	Number      *string    `json:"number"`
	SyncedAt    *time.Time `json:"synced_at"`
	DueDate     *string    `json:"due_date"`
}

// LineItem is one line of an order.
type LineItem struct {
	ID             string `json:"id"`
	VariantID      string `json:"variant_id"`
	ProductTitle   string `json:"product_title"`
	SKU            string `json:"sku"`
	VariantLabel   string `json:"variant_label"`
	Quantity       int    `json:"quantity"`
	UnitPriceCents int    `json:"unit_price_cents"`
	SubtotalCents  int    `json:"subtotal_cents"`
	DiscountCents  int    `json:"discount_cents"`
	TaxCents       int    `json:"tax_cents"`
	TotalCents     int    `json:"total_cents"`
}

// Adjustment is a discount, or other change, to an order or one of its lines.
type Adjustment struct {
	ID          string  `json:"id"`
	LineItemID  *string `json:"line_item_id"`
	Label       string  `json:"label"`
	AmountCents int     `json:"amount_cents"`
	SourceType  string  `json:"source_type"`
}

// Shipment is a parcel sent for an order. Never its label's URL: anyone who
// has it can fetch the label, the customer's address on it.
type Shipment struct {
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	Provider       string     `json:"provider"`
	Carrier        string     `json:"carrier"`
	Service        string     `json:"service"`
	TrackingNumber string     `json:"tracking_number"`
	LabelCostCents int        `json:"label_cost_cents"`
	LabelCurrency  string     `json:"label_currency"`
	WeightOz       float64    `json:"weight_oz"`
	RefundStatus   string     `json:"refund_status"`
	CreatedAt      time.Time  `json:"created_at"`
	ShippedAt      *time.Time `json:"shipped_at"`
	DeliveredAt    *time.Time `json:"delivered_at"`
	RefundedAt     *time.Time `json:"refunded_at"`
}
