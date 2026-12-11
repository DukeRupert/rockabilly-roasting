package storefront

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/ui/layouts"
)

func cents(n int) *int { return &n }

// A coffee sold in three sizes and two grinds: SEO step 39 wants one Offer
// per size chip, each with that size's own price and SKU, in chip order.
func TestProductLDOffers_OnePerSize(t *testing.T) {
	sizeOpt := domain.ProductOption{ID: uuid.New(), Name: "Weight"}
	grindOpt := domain.ProductOption{ID: uuid.New(), Name: "Grind"}
	oz12 := domain.ProductOptionValue{ID: uuid.New(), Value: "12oz"}
	lb3 := domain.ProductOptionValue{ID: uuid.New(), Value: "3lb"}
	lb5 := domain.ProductOptionValue{ID: uuid.New(), Value: "5lb"}
	whole := domain.ProductOptionValue{ID: uuid.New(), Value: "whole bean"}
	drip := domain.ProductOptionValue{ID: uuid.New(), Value: "drip"}

	props := ProductDetailProps{
		CurrencyCode: "USD",
		Options: []OptionWithValues{
			{Option: grindOpt, Values: []domain.ProductOptionValue{whole, drip}},
			{Option: sizeOpt, Values: []domain.ProductOptionValue{oz12, lb3, lb5}},
		},
		VariantMap:   map[string]VariantOptionEntry{},
		DefaultPrice: cents(1800),
		DefaultSKU:   "CT-12-WB",
	}
	// Variants listed 5 lb first, to show order follows the chips, not the list.
	add := func(sku string, price int, vals ...domain.ProductOptionValue) {
		v := domain.Variant{ID: uuid.New(), SKU: sku}
		props.Variants = append(props.Variants, VariantWithPrice{Variant: v, BasePrice: cents(price)})
		var ids []string
		for _, val := range vals {
			ids = append(ids, val.ID.String())
		}
		props.VariantMap[v.ID.String()] = VariantOptionEntry{OptionValueIDs: ids, Price: cents(price)}
	}
	add("CT-5-WB", 9600, whole, lb5)
	add("CT-5-DR", 9600, drip, lb5)
	add("CT-12-WB", 1800, whole, oz12)
	add("CT-12-DR", 1800, drip, oz12)
	add("CT-3-WB", 6480, whole, lb3)

	offers := productLDOffers(props, "https://rockabillyroasting.com/catalog/chop-top")
	require.Len(t, offers, 3)
	want := []struct{ name, sku, price string }{
		{"12oz", "CT-12-WB", "18.00"},
		{"3lb", "CT-3-WB", "64.80"},
		{"5lb", "CT-5-WB", "96.00"},
	}
	for i, w := range want {
		assert.Equal(t, w.name, offers[i]["name"])
		assert.Equal(t, w.sku, offers[i]["sku"])
		assert.Equal(t, w.price, offers[i]["price"])
		assert.Equal(t, map[string]any{"@id": layouts.ReturnPolicyID}, offers[i]["hasMerchantReturnPolicy"])
	}
}

// A size with no priced variant gets no Offer; a product with no size option
// keeps the single default Offer.
func TestProductLDOffers_Fallbacks(t *testing.T) {
	sizeOpt := domain.ProductOption{ID: uuid.New(), Name: "Size"}
	oz12 := domain.ProductOptionValue{ID: uuid.New(), Value: "12oz"}
	lb2 := domain.ProductOptionValue{ID: uuid.New(), Value: "2lb"}
	v := domain.Variant{ID: uuid.New(), SKU: "X-12"}
	props := ProductDetailProps{
		CurrencyCode: "USD",
		Options:      []OptionWithValues{{Option: sizeOpt, Values: []domain.ProductOptionValue{oz12, lb2}}},
		Variants:     []VariantWithPrice{{Variant: v, BasePrice: cents(1800)}},
		VariantMap:   map[string]VariantOptionEntry{v.ID.String(): {OptionValueIDs: []string{oz12.ID.String()}}},
	}
	offers := productLDOffers(props, "u")
	require.Len(t, offers, 1)
	assert.Equal(t, "12oz", offers[0]["name"])

	mug := ProductDetailProps{CurrencyCode: "USD", DefaultPrice: cents(2400), DefaultSKU: "MUG"}
	offers = productLDOffers(mug, "u")
	require.Len(t, offers, 1)
	assert.Equal(t, "MUG", offers[0]["sku"])
	assert.Equal(t, "24.00", offers[0]["price"])
	assert.Nil(t, offers[0]["name"])
}

func TestCoffeeLDProperties(t *testing.T) {
	assert.Nil(t, coffeeLDProperties(nil))
	got := coffeeLDProperties(&CoffeeAttrs{RoastLevel: "dark", OriginType: "blend", Regions: []string{"Ethiopia", "Colombia", "Brazil"}})
	assert.Equal(t, []map[string]any{
		{"@type": "PropertyValue", "name": "Roast level", "value": "Dark"},
		{"@type": "PropertyValue", "name": "Origin", "value": "Blend — Ethiopia, Colombia, Brazil"},
	}, got)
}

// SEO step 44: the main image's alt is a sentence, never the file name admin
// stored for it.
func TestProductImageAlt(t *testing.T) {
	fileName := []domain.ProductMedia{{AltText: "White_Coffee_pkcyol-r0m1xj3w-4_large"}}

	chop := ProductDetailProps{Product: &domain.Product{Title: "Chop Top"}, Media: fileName, Coffee: &CoffeeAttrs{RoastLevel: "dark"}}
	assert.Equal(t, "Bag of Chop Top dark roast coffee from Rockabilly Roasting Co.", productImageAlt(chop))

	cascadia := ProductDetailProps{Product: &domain.Product{Title: "Cascadia"}, Media: fileName, Coffee: &CoffeeAttrs{RoastLevel: "medium", IsDecaf: true}}
	assert.Equal(t, "Bag of Cascadia medium roast decaf coffee from Rockabilly Roasting Co.", productImageAlt(cascadia))

	noRoast := ProductDetailProps{Product: &domain.Product{Title: "Dealer's Choice"}, Coffee: &CoffeeAttrs{}}
	assert.Equal(t, "Bag of Dealer's Choice coffee from Rockabilly Roasting Co.", productImageAlt(noRoast))

	mug := ProductDetailProps{Product: &domain.Product{Title: "Diner Mug"}, Media: fileName}
	assert.Equal(t, "Diner Mug", productImageAlt(mug), "a file name is never used as alt text")
	mug.Media = []domain.ProductMedia{{AltText: "Black diner mug with the shield logo"}}
	assert.Equal(t, "Black diner mug with the shield logo", productImageAlt(mug))
}

// The thumbnail gallery swaps each image's alt onto the main image, so a
// stored file name must never reach it, not even by clicking the first
// thumbnail back.
func TestProductMediaAlt(t *testing.T) {
	props := ProductDetailProps{
		Product: &domain.Product{Title: "Chop Top"},
		Coffee:  &CoffeeAttrs{RoastLevel: "dark"},
		Media: []domain.ProductMedia{
			{AltText: "White_Coffee_pkcyol-r0m1xj3w-4_large"},
			{AltText: "IMG_2231"},
			{AltText: "Chop Top beans in the cooling tray"},
		},
	}
	bag := "Bag of Chop Top dark roast coffee from Rockabilly Roasting Co."
	assert.Equal(t, bag, productMediaAlt(props, 0))
	assert.Equal(t, bag, productMediaAlt(props, 1))
	assert.Equal(t, "Chop Top beans in the cooling tray", productMediaAlt(props, 2))
}

func TestSizeOptionSkipsGrindSize(t *testing.T) {
	opts := []OptionWithValues{
		{Option: domain.ProductOption{Name: "Grind Size"}},
		{Option: domain.ProductOption{Name: "Weight"}},
	}
	got := sizeOption(opts)
	require.NotNil(t, got)
	assert.Equal(t, "Weight", got.Option.Name)
}
