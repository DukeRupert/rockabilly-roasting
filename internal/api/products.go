package api

import (
	"net/http"
	"time"
)

var productRoutes = []Route{
	{
		Name: "products.list", Method: http.MethodGet, Path: "/api/v1/products",
		Summary: "Products in the catalog.", Perm: "products:view",
		Params: listParams(
			Param{Name: "status", In: "query", Type: "string", Enum: ProductStatuses},
			Param{Name: "search", In: "query", Type: "string", Help: "title or description"},
		),
	},
	{
		Name: "products.get", Method: http.MethodGet, Path: "/api/v1/products/{id}",
		Summary: "One product, with its variants, their base prices and options.", Perm: "products:view",
		Params: []Param{idParam("product")},
	},
}

// ProductStatuses are a product's states. web's tests hold them to domain's.
var ProductStatuses = []string{"draft", "active", "archived"}

// ProductSummary is a product in a list.
type ProductSummary struct {
	ID           string    `json:"id"`
	Slug         string    `json:"slug"`
	Title        string    `json:"title"`
	Status       string    `json:"status"`
	Visibility   string    `json:"visibility"`
	Subscribable bool      `json:"subscribable"`
	Featured     bool      `json:"featured"`
	TaxExempt    bool      `json:"tax_exempt"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Product is one product in full.
type Product struct {
	ProductSummary
	Description   string     `json:"description"`
	AvailableOn   *time.Time `json:"available_on"`
	DiscontinueOn *time.Time `json:"discontinue_on"`
	// Currency is the one the variants' base prices are in.
	Currency string    `json:"currency"`
	Variants []Variant `json:"variants"`
	// Options are what tells the variants apart (Size, Grind), each with
	// its values; a variant names the values it has.
	Options []ProductOption `json:"options"`
}

// ProductOption is one of a product's options, with its values.
type ProductOption struct {
	ID       string               `json:"id"`
	Name     string               `json:"name"`
	Position int                  `json:"position"`
	Values   []ProductOptionValue `json:"values"`
}

// ProductOptionValue is one value of an option.
type ProductOptionValue struct {
	ID       string `json:"id"`
	Value    string `json:"value"`
	Position int    `json:"position"`
}

// Variant is one of a product's variants. PriceCents is its base price, nil
// when it has none.
type Variant struct {
	ID                 string     `json:"id"`
	SKU                string     `json:"sku"`
	Label              string     `json:"label"`
	Position           int        `json:"position"`
	IsDefault          bool       `json:"is_default"`
	WeightGrams        *int       `json:"weight_grams"`
	PriceCents         *int       `json:"price_cents"`
	RetailAvailable    bool       `json:"retail_available"`
	WholesaleAvailable bool       `json:"wholesale_available"`
	WholesaleMinQty    *int       `json:"wholesale_min_qty"`
	WholesaleMultiple  *int       `json:"wholesale_multiple"`
	ArchivedAt         *time.Time `json:"archived_at"`
	// OptionValueIDs are the values it has, one per option.
	OptionValueIDs []string `json:"option_value_ids"`
}
