package storefront

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// The marketing spec's launch gate checks DECAF and ESPRESSO ONLY by surface:
// catalog card, Daily Grind card (which the quiz result reuses), home,
// "Lighter or darker?" cards, cart line and product page. "One surface
// showing Cascadia without DECAF is a fail", so each surface is rendered
// here, not just the helper: the defect this guards against is a call site
// that forgets the stamp.

var (
	decafCoffee    = &CoffeeAttrs{RoastLevel: "medium", IsDecaf: true}
	espressoCoffee = &CoffeeAttrs{IsWhiteCoffee: true, IsEspressoOnly: true}
	plainCoffee    = &CoffeeAttrs{RoastLevel: "dark"}
)

func renderTo(t *testing.T, c templ.Component) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, c.Render(context.Background(), &buf))
	return buf.String()
}

func TestCoffeeTags(t *testing.T) {
	assert.Nil(t, CoffeeTags(nil))
	assert.Nil(t, CoffeeTags(plainCoffee))
	assert.Equal(t, []string{"Decaf"}, CoffeeTags(decafCoffee))
	assert.Equal(t, []string{"White coffee", "Espresso only"}, CoffeeTags(espressoCoffee), "what it is, then how to brew it")
	assert.Equal(t, []string{"Espresso only"}, CoffeeTags(&CoffeeAttrs{IsEspressoOnly: true}))
	assert.Equal(t, "Rev It Up (White coffee, Espresso only)", TitleWithTags("Rev It Up", CoffeeTags(espressoCoffee)))
	assert.Equal(t, "Chop Top", TitleWithTags("Chop Top", nil))
	assert.Equal(t, []string{"Decaf", "Espresso only"}, CoffeeTags(&CoffeeAttrs{IsDecaf: true, IsEspressoOnly: true}))
}

func TestCoffeeTagStampsOnEverySurface(t *testing.T) {
	product := domain.Product{ID: uuid.New(), Title: "Cascadia", Slug: "cascadia"}
	price := 1800

	surfaces := map[string]func(c *CoffeeAttrs) templ.Component{
		"catalog card": func(c *CoffeeAttrs) templ.Component {
			return productCardPaper(ProductCard{Product: product, BasePrice: &price, Coffee: c})
		},
		"Daily Grind and quiz card": func(c *CoffeeAttrs) templ.Component {
			return subscriptionProductCardPaper(SubscriptionProductCard{Product: product, BasePrice: &price, Coffee: c})
		},
		"home featured coffee": func(c *CoffeeAttrs) templ.Component {
			return HomeContent(HomePageProps{FeaturedProduct: &ProductCard{Product: product, BasePrice: &price, Coffee: c}})
		},
		"lighter or darker card": func(c *CoffeeAttrs) templ.Component {
			return productNavCard(&ProductNav{Title: product.Title, Slug: product.Slug, RoastLevel: "medium", Coffee: c}, false, true)
		},
		"cart line": func(c *CoffeeAttrs) templ.Component {
			return CartContent(CartPageProps{Items: []CartItemDisplay{{
				ItemID: uuid.New(), ProductTitle: product.Title, ProductSlug: product.Slug,
				Quantity: 1, UnitPrice: price, LineTotal: price, Coffee: c,
			}}, Subtotal: price})
		},
		"subscribe box line": func(c *CoffeeAttrs) templ.Component {
			return subscribeLineCard(SubscribeLineProps{ProductTitle: product.Title, Tags: CoffeeTags(c)}, false, time.UTC)
		},
		"wholesale order sheet": func(c *CoffeeAttrs) templ.Component {
			return WholesalePortalContent(WholesalePortalProps{Products: []QuickOrderProduct{{ID: product.ID, Title: product.Title, Tags: CoffeeTags(c)}}})
		},
		"product page": func(c *CoffeeAttrs) templ.Component {
			return ProductContent(ProductDetailProps{Product: &product, Coffee: c})
		},
	}

	for name, render := range surfaces {
		t.Run(name, func(t *testing.T) {
			decaf := renderTo(t, render(decafCoffee))
			assert.True(t, containsTag(decaf, "Decaf"), "%s: Cascadia must carry DECAF", name)

			espresso := renderTo(t, render(espressoCoffee))
			assert.True(t, containsTag(espresso, "Espresso only"), "%s: Rev It Up must carry ESPRESSO ONLY", name)

			assert.True(t, containsTag(espresso, "White coffee"), "%s: Rev It Up must carry WHITE COFFEE", name)

			plain := renderTo(t, render(plainCoffee))
			assert.False(t, containsTag(plain, "Decaf"), "%s: a caffeinated coffee carries no DECAF stamp", name)
			assert.False(t, containsTag(plain, "White coffee"), "%s: a regular coffee carries no WHITE COFFEE stamp", name)
			assert.False(t, containsTag(plain, "Espresso only"), "%s: a drip coffee carries no ESPRESSO ONLY stamp", name)
		})
	}
}

// containsTag reports whether html holds the stamp span for tag. templ
// renders the span's text with surrounding whitespace trimmed, so the
// closing-tag match is exact.
func containsTag(html, tag string) bool {
	return strings.Contains(html, ">"+tag+"</span>")
}

func TestCatalogCardShowsTheRealBagSize(t *testing.T) {
	product := domain.Product{ID: uuid.New(), Title: "Rev It Up", Slug: "rev-it-up"}
	price := 2400

	got := renderTo(t, productCardPaper(ProductCard{Product: product, BasePrice: &price, SizeLabel: "1lb"}))
	assert.True(t, strings.Contains(got, "1lb"), "the card names the default bag's size")
	assert.False(t, strings.Contains(got, "12oz"), "Rev It Up has no 12oz bag")

	got = renderTo(t, productCardPaper(ProductCard{Product: product, BasePrice: &price}))
	assert.False(t, strings.Contains(got, "12oz"), "no size known: show the price alone, never a guessed 12oz")
	assert.False(t, strings.Contains(got, "$24.00 ·"), "no stray separator without a size")
}

// The wrapper's spacing classes reach the page as classes. Passing them on as
// a bare []any once rendered "--templ-css-class-unknown-type" instead, which
// no test caught because each only looked for the stamp text.
func TestCoffeeTagStampsKeepTheirClasses(t *testing.T) {
	got := renderTo(t, coffeeTagStamps(decafCoffee, "mt-1.5", templ.KV("sm:justify-end", true), templ.KV("hidden", false)))
	assert.Contains(t, got, `class="flex flex-wrap gap-1.5 mt-1.5 sm:justify-end"`)
	assert.False(t, strings.Contains(got, "unknown-type"))

	for name, html := range map[string]string{
		"cart line":    renderTo(t, CartContent(CartPageProps{Items: []CartItemDisplay{{ItemID: uuid.New(), ProductTitle: "Cascadia", ProductSlug: "cascadia", Quantity: 1, Coffee: decafCoffee}}})),
		"product page": renderTo(t, ProductContent(ProductDetailProps{Product: &domain.Product{ID: uuid.New(), Title: "Cascadia", Slug: "cascadia"}, Coffee: decafCoffee})),
		"nav card":     renderTo(t, productNavCard(&ProductNav{Title: "Cascadia", Slug: "cascadia", Coffee: decafCoffee}, true, true)),
	} {
		assert.False(t, strings.Contains(html, "unknown-type"), "%s: stamp classes render as classes", name)
	}
}
