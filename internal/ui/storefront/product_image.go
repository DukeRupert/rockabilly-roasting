package storefront

import (
	"strings"

	"github.com/dukerupert/hiri/internal/platform/media"
)

// productImageAlt is the main product image's alt text (SEO step 44). For a
// coffee it is the sentence the spec gives, "Bag of Chop Top dark roast coffee
// from Rockabilly Roasting Co.": the alt text stored in admin is, for most
// products, the photo's file name (White_Coffee_pkcyol-r0m1xj3w-4_large),
// which tells a screen reader nothing. Anything else keeps its stored alt
// text when that reads as words, and falls back to the product's name.
func productImageAlt(props ProductDetailProps) string {
	title := props.Product.Title
	if c := props.Coffee; c != nil {
		kind := "coffee"
		if c.IsDecaf {
			kind = "decaf coffee"
		} else if c.IsWhiteCoffee {
			kind = "white coffee"
		}
		if roast := strings.ToLower(roastLevelLabel(c.RoastLevel)); roast != "" {
			kind = roast + " roast " + kind
		}
		return "Bag of " + title + " " + kind + " from Rockabilly Roasting Co."
	}
	if len(props.Media) > 0 && strings.Contains(strings.TrimSpace(props.Media[0].AltText), " ") {
		return props.Media[0].AltText
	}
	return title
}

// productMediaAlt is the alt text for the i-th product image, which the
// thumbnail gallery swaps into the main image. The first image is the bag
// (productImageAlt); any other keeps its stored alt text when that reads as
// words, and otherwise borrows the bag's sentence, so clicking a thumbnail
// can't put a file name back on the main image.
func productMediaAlt(props ProductDetailProps, i int) string {
	if i > 0 && i < len(props.Media) && strings.Contains(strings.TrimSpace(props.Media[i].AltText), " ") {
		return props.Media[i].AltText
	}
	return productImageAlt(props)
}

// productMainImageURL is the main product image at the size the page shows it
// (800x800). The page preloads the same URL, so the two must agree.
func productMainImageURL(props ProductDetailProps) string {
	if len(props.Media) == 0 || props.MediaConfig == nil {
		return ""
	}
	return props.MediaConfig.ProductImageURL(props.Media[0].R2Key, media.VariantHero)
}
