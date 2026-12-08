package api

import "net/http"

var fulfillmentRoutes = []Route{
	{
		Name: "fulfillment.queue", Method: http.MethodGet, Path: "/api/v1/fulfillment",
		Summary: "The fulfillment queue: orders waiting on the shop, by view, as the admin's Fulfillment page shows them.",
		Perm:    "orders:view",
		Params: listParams(
			Param{Name: "view", In: "query", Type: "string", Enum: FulfillmentViews,
				Help: "needs_action (default): not yet packed or picked up; ready_to_ship: packed, waiting to go; shipped; delivered; all"},
			Param{Name: "channel", In: "query", Type: "string", Enum: OrderChannels, Help: "retail or wholesale; both when left out"},
		),
	},
	{
		Name: "fulfillment.load_list", Method: http.MethodGet, Path: "/api/v1/fulfillment/load-list",
		Summary: "The local delivery load list: every delivery order waiting to go out, and the pounds of each coffee to load.",
		Perm:    "orders:view",
		Params: []Param{
			{Name: "channel", In: "query", Type: "string", Enum: OrderChannels, Help: "retail or wholesale; both when left out"},
		},
	},
}

// FulfillmentViews are the queue's views, as the admin's tabs name them.
var FulfillmentViews = []string{"needs_action", "ready_to_ship", "shipped", "delivered", "all"}

// QueueOrder is an order in the fulfillment queue.
type QueueOrder struct {
	OrderSummary
	// AccountPastDue is a wholesale account with invoices past terms: the
	// shop holds new fulfillment for it until the balance clears.
	AccountPastDue bool `json:"account_past_due"`
}

// FulfillmentQueue is GET /api/v1/fulfillment: a page of the view, and how
// many orders each view holds.
type FulfillmentQueue struct {
	View   string            `json:"view"`
	Counts FulfillmentCounts `json:"counts"`
	List[QueueOrder]
}

// FulfillmentCounts is how many orders each queue view holds.
type FulfillmentCounts struct {
	NeedsAction int `json:"needs_action"`
	ReadyToShip int `json:"ready_to_ship"`
	Shipped     int `json:"shipped"`
	Delivered   int `json:"delivered"`
	All         int `json:"all"`
	LoadList    int `json:"load_list"`
}

// LoadList is GET /api/v1/fulfillment/load-list.
type LoadList struct {
	Orders []QueueOrder `json:"orders"`
	// Lines are the coffee to load, one per product, over every order in
	// Orders.
	Lines []LoadLine `json:"lines"`
}

// LoadLine is one product's share of the load. UnitsMissingWeight are units
// whose variant has no weight on record, and so are not in WeightGrams.
type LoadLine struct {
	ProductID          string  `json:"product_id"`
	Title              string  `json:"title"`
	Units              int     `json:"units"`
	WeightGrams        int     `json:"weight_grams"`
	Pounds             float64 `json:"pounds"`
	UnitsMissingWeight int     `json:"units_missing_weight"`
}
