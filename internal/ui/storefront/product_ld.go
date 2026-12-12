package storefront

import (
	"fmt"
	"strings"

	"github.com/dukerupert/hiri/internal/ui/layouts"
)

// sizeOption returns the product's bag-size option: the one named "Size" or
// "Weight" (the catalog uses both), or nil when the product has none. A
// "Grind Size" option is a grind, not a bag.
func sizeOption(opts []OptionWithValues) *OptionWithValues {
	for i := range opts {
		name := strings.ToLower(opts[i].Option.Name)
		if strings.Contains(name, "grind") {
			continue
		}
		if strings.Contains(name, "size") || strings.Contains(name, "weight") {
			return &opts[i]
		}
	}
	return nil
}

// productLDOffers is the Product block's offers: one per bag size, each with
// its own price and SKU, in the order the size chips show them (SEO step 39).
// A size's SKU and price come from its first priced variant (the grind on a
// bag doesn't change its price). Each Offer points at the shop's one return
// policy by @id rather than repeating it.
//
// A product with no size option, or whose sizes match no priced variant,
// gets the single default Offer it always had.
func productLDOffers(props ProductDetailProps, productURL string) []map[string]any {
	offer := func(name, sku string, cents int) map[string]any {
		o := map[string]any{
			"@type":                   "Offer",
			"price":                   fmt.Sprintf("%.2f", float64(cents)/100),
			"priceCurrency":           props.CurrencyCode,
			"availability":            "https://schema.org/InStock",
			"url":                     productURL,
			"hasMerchantReturnPolicy": map[string]any{"@id": layouts.ReturnPolicyID},
		}
		if name != "" {
			o["name"] = name
		}
		if sku != "" {
			o["sku"] = sku
		}
		return o
	}

	var offers []map[string]any
	if size := sizeOption(props.Options); size != nil {
		for _, val := range size.Values {
			valID := val.ID.String()
			for _, v := range props.Variants {
				if v.BasePrice == nil || !hasOptionValue(props.VariantMap[v.Variant.ID.String()], valID) {
					continue
				}
				offers = append(offers, offer(val.Value, v.Variant.SKU, *v.BasePrice))
				break
			}
		}
	}
	if len(offers) == 0 && props.DefaultPrice != nil {
		offers = append(offers, offer("", props.DefaultSKU, *props.DefaultPrice))
	}
	return offers
}

func hasOptionValue(entry VariantOptionEntry, valueID string) bool {
	for _, id := range entry.OptionValueIDs {
		if id == valueID {
			return true
		}
	}
	return false
}

// coffeeLDProperties names a coffee's roast level and origin as Product
// additionalProperty entries (SEO step 39). Empty for a product without
// coffee attributes.
func coffeeLDProperties(c *CoffeeAttrs) []map[string]any {
	if c == nil {
		return nil
	}
	var props []map[string]any
	add := func(name, value string) {
		if value != "" {
			props = append(props, map[string]any{"@type": "PropertyValue", "name": name, "value": value})
		}
	}
	add("Roast level", roastLevelLabel(c.RoastLevel))
	add("Origin", originLine(c))
	return props
}
