package web

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
)

// apiCurrency is the currency the catalog's base prices are kept in.
const apiCurrency = "USD"

// handleAPIProductsList is GET /api/v1/products.
func (d *Deps) handleAPIProductsList(w http.ResponseWriter, r *http.Request) {
	limit, offset := apiPage(r)
	f := store.ProductFilter{Search: queryString(r, "search"), Limit: limit, Offset: offset}
	if v := queryString(r, "status"); v != "" {
		s := domain.ProductStatus(v)
		f.Status = &s
	}
	ctx := r.Context()
	var products []domain.Product
	var total int
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		if products, txErr = d.CatalogService.ListProducts(ctx, tx, f); txErr != nil {
			return txErr
		}
		total, txErr = d.CatalogService.CountProducts(ctx, tx, f)
		return txErr
	}); err != nil {
		Error(w, r, err)
		return
	}
	items := make([]api.ProductSummary, 0, len(products))
	for i := range products {
		items = append(items, apiProductSummary(&products[i]))
	}
	JSON(w, http.StatusOK, api.List[api.ProductSummary]{Items: items, Total: total, Limit: limit, Offset: offset})
}

// handleAPIProductsGet is GET /api/v1/products/{id}: the product, its
// variants with each one's base price and label, and its options. No stock:
// the shop roasts to order.
func (d *Deps) handleAPIProductsGet(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r)
	if err != nil {
		Error(w, r, err)
		return
	}
	ctx := r.Context()
	var out api.Product
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		p, txErr := d.CatalogService.GetProduct(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		variants, txErr := d.CatalogService.ListVariants(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		prices, txErr := d.PricingService.ListBasePricesByProduct(ctx, tx, id, apiCurrency)
		if txErr != nil {
			return txErr
		}
		options, txErr := d.CatalogService.ListProductOptions(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		out = api.Product{
			ProductSummary: apiProductSummary(p),
			Description:    p.Description,
			AvailableOn:    utcPtr(p.AvailableOn),
			DiscontinueOn:  utcPtr(p.DiscontinueOn),
			Currency:       apiCurrency,
			Variants:       make([]api.Variant, 0, len(variants)),
			Options:        make([]api.ProductOption, 0, len(options)),
		}
		names := map[string]string{}
		for _, o := range options {
			values, txErr := d.CatalogService.ListProductOptionValues(ctx, tx, o.ID)
			if txErr != nil {
				return txErr
			}
			opt := api.ProductOption{ID: o.ID.String(), Name: o.Name, Position: o.Position, Values: make([]api.ProductOptionValue, 0, len(values))}
			for _, v := range values {
				opt.Values = append(opt.Values, api.ProductOptionValue{ID: v.ID.String(), Value: v.Value, Position: v.Position})
				names[v.ID.String()] = v.Value
			}
			out.Options = append(out.Options, opt)
		}
		for _, v := range variants {
			var price *int
			if cents, ok := prices[v.ID]; ok {
				price = &cents
			}
			vovs, txErr := d.CatalogService.ListVariantOptionValues(ctx, tx, v.ID)
			if txErr != nil {
				return txErr
			}
			valueIDs := make([]string, 0, len(vovs))
			label := ""
			for _, vov := range vovs {
				valueIDs = append(valueIDs, vov.ProductOptionValueID.String())
				if n := names[vov.ProductOptionValueID.String()]; n != "" {
					if label != "" {
						label += " / "
					}
					label += n
				}
			}
			out.Variants = append(out.Variants, api.Variant{
				ID: v.ID.String(), SKU: v.SKU, Label: label, Position: v.Position, IsDefault: v.IsDefault,
				WeightGrams: v.WeightGrams, PriceCents: price,
				RetailAvailable: v.RetailAvailable, WholesaleAvailable: v.WholesaleAvailable,
				WholesaleMinQty: v.WholesaleMinQty, WholesaleMultiple: v.WholesaleMultiple,
				ArchivedAt: utcPtr(v.ArchivedAt), OptionValueIDs: valueIDs,
			})
		}
		return nil
	}); err != nil {
		Error(w, r, err)
		return
	}
	JSON(w, http.StatusOK, out)
}

func apiProductSummary(p *domain.Product) api.ProductSummary {
	return api.ProductSummary{
		ID: p.ID.String(), Slug: p.Slug, Title: p.Title, Status: string(p.Status), Visibility: string(p.Visibility),
		Subscribable: p.Subscribable, Featured: p.IsFeatured, TaxExempt: p.TaxExempt,
		CreatedAt: utc(p.CreatedAt), UpdatedAt: utc(p.UpdatedAt),
	}
}
