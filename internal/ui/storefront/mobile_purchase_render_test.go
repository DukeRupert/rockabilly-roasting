package storefront

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// renderProduct and productFixture serve the product page's buy box tests
// (product_buy_test.go); the cart's phone tests follow.

func renderProduct(t *testing.T, props ProductDetailProps) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, ProductContent(props).Render(context.Background(), &buf))
	return buf.String()
}

func productFixture() ProductDetailProps {
	small, large := 1800, 6480
	productID, optionID := uuid.New(), uuid.New()
	smallID, largeID := uuid.New(), uuid.New()
	smallValueID, largeValueID := uuid.New(), uuid.New()

	return ProductDetailProps{
		Product: &domain.Product{ID: productID, Title: "2-Stroke", Slug: "2-stroke"},
		Variants: []VariantWithPrice{
			{Variant: domain.Variant{ID: smallID, SKU: "2S-12OZ"}, BasePrice: &small},
			{Variant: domain.Variant{ID: largeID, SKU: "2S-3LB"}, BasePrice: &large},
		},
		Options: []OptionWithValues{{
			Option: domain.ProductOption{ID: optionID, ProductID: productID, Name: "Weight"},
			Values: []domain.ProductOptionValue{
				{ID: smallValueID, ProductOptionID: optionID, Value: "12oz"},
				{ID: largeValueID, ProductOptionID: optionID, Value: "3lb"},
			},
		}},
		VariantMap: map[string]VariantOptionEntry{
			smallID.String(): {OptionValueIDs: []string{smallValueID.String()}, Price: &small},
			largeID.String(): {OptionValueIDs: []string{largeValueID.String()}, Price: &large},
		},
		DefaultPrice: &small,
		CurrencyCode: "USD",
	}
}

func renderCart(t *testing.T, props CartPageProps) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, CartContent(props).Render(context.Background(), &buf))
	return buf.String()
}

func cartFixture() CartPageProps {
	return CartPageProps{
		CartID: uuid.New(),
		Items: []CartItemDisplay{{
			ItemID:       uuid.New(),
			VariantID:    uuid.New(),
			ProductTitle: "2-Stroke",
			ProductSlug:  "2-stroke",
			VariantLabel: "12oz · whole bean",
			SKU:          "2S-12OZ",
			Quantity:     2,
			UnitPrice:    1800,
			LineTotal:    3600,
		}},
		Subtotal:  3600,
		CartCount: 2,
	}
}

// Alpine's $el inside an x-data method is whichever element invoked it — the
// clicked button — not the component root. Submitting through $el silently does
// nothing but log a TypeError, so the quantity never reaches the server.
func TestCartQuantityStepperSubmitsThroughRoot(t *testing.T) {
	html := renderCart(t, cartFixture())

	assert.Contains(t, html, "$root.requestSubmit()",
		"the stepper must submit the form ($root), not the button that was clicked ($el)")
	assert.NotContains(t, html, "$el.requestSubmit()",
		"$el is the clicked button here and has no requestSubmit")
}

// Every control on a cart line is a touch target on the surface this page was
// rebuilt for.
func TestCartLineControlsMeetTouchTargetSize(t *testing.T) {
	html := renderCart(t, cartFixture())

	for _, label := range []string{"Decrease quantity for 2-Stroke", "Increase quantity for 2-Stroke", "Remove 2-Stroke from cart"} {
		idx := strings.Index(html, label)
		require.NotEqual(t, -1, idx, "expected a control labelled %q", label)
		tagStart := strings.LastIndex(html[:idx], "<button")
		require.NotEqual(t, -1, tagStart)
		tagEnd := strings.Index(html[idx:], ">") + idx
		assert.Contains(t, html[tagStart:tagEnd], "min-h-11",
			"control %q should be at least 44px tall", label)
	}
}

// An empty cart has nothing to check out, so it gets no sticky checkout bar.
func TestCartMobileBarOnlyWithItems(t *testing.T) {
	full := renderCart(t, cartFixture())
	assert.Contains(t, full, `id="cart-mobile-bar"`)

	empty := renderCart(t, CartPageProps{CartID: uuid.New()})
	assert.NotContains(t, empty, `id="cart-mobile-bar"`)
}

func TestMobileBuyBarAbsentWithoutVariants(t *testing.T) {
	props := productFixture()
	props.Variants = nil
	props.VariantMap = nil
	props.Options = nil

	html := renderProduct(t, props)

	assert.NotContains(t, html, `id="mobile-buy-bar"`)
}

// The image column must fill its grid cell. mx-auto alone shrinks it to its
// content, which for a single-image product (no thumbnail strip) is nothing:
// the Holiday Blend launched with its bag shot collapsed to 4px on desktop.
func TestProductImageColumnFillsItsCell(t *testing.T) {
	props := newCoffeeFixture("holiday-blend", "Holiday Blend", []string{"12oz"}, map[string]int{"12oz": 1900}).props
	props.Media = []domain.ProductMedia{{R2Key: "products/x", AltText: "bag"}}
	html := renderProduct(t, props)
	m := regexp.MustCompile(`id="product-image-column" class="([^"]*)"`).FindStringSubmatch(html)
	require.NotNil(t, m, "image column not found")
	assert.Contains(t, strings.Fields(m[1]), "w-full")
}
