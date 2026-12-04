package storefront

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The shipping page once hardcoded "$40" while checkout waived shipping at
// $50. The paragraph is now written from the settings checkout charges by.
func TestShippingRatesCopy(t *testing.T) {
	threshold := 5000

	t.Run("flat rate and threshold from settings", func(t *testing.T) {
		got := shippingRatesCopy(ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &threshold})
		assert.Equal(t, "Shipping is a flat $6 per order. Orders of $50 or more ship free, counted after any discount.", got)
	})

	t.Run("cents are kept when the amount is not whole dollars", func(t *testing.T) {
		odd := 4250
		got := shippingRatesCopy(ShippingProps{RatesKnown: true, FlatRateCents: 650, FreeShippingThresholdCents: &odd})
		assert.Equal(t, "Shipping is a flat $6.50 per order. Orders of $42.50 or more ship free, counted after any discount.", got)
	})

	t.Run("no threshold configured", func(t *testing.T) {
		assert.Equal(t, "Shipping is a flat $6 per order.", shippingRatesCopy(ShippingProps{RatesKnown: true, FlatRateCents: 600}))
	})

	t.Run("free flat rate", func(t *testing.T) {
		assert.Equal(t, "Shipping is free on every order.", shippingRatesCopy(ShippingProps{RatesKnown: true}))
	})

	t.Run("a $0 threshold reads as free shipping", func(t *testing.T) {
		zero := 0
		assert.Equal(t, "Shipping is free on every order.", shippingRatesCopy(ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &zero}))
	})

	t.Run("free local delivery is named", func(t *testing.T) {
		got := shippingRatesCopy(ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &threshold, LocalDelivery: true})
		assert.Equal(t, "Shipping is a flat $6 per order. Orders of $50 or more ship free, counted after any discount. Local delivery is free, and checkout offers it when your address is in our delivery area.", got)
	})

	t.Run("local pickup alone, and both", func(t *testing.T) {
		pickup := shippingRatesCopy(ShippingProps{RatesKnown: true, FlatRateCents: 600, LocalPickup: true})
		assert.Equal(t, "Shipping is a flat $6 per order. Pickup at the shop is free, and checkout offers it when your address is in our local area.", pickup)
		both := shippingRatesCopy(ShippingProps{RatesKnown: true, FlatRateCents: 600, LocalDelivery: true, LocalPickup: true})
		assert.Contains(t, both, "Local delivery and pickup are free")
	})

	t.Run("settings unavailable names no figures", func(t *testing.T) {
		got := shippingRatesCopy(ShippingProps{FlatRateCents: 600, FreeShippingThresholdCents: &threshold})
		assert.Equal(t, "Your shipping cost is shown at checkout before you pay.", got)
	})
}

// The search description repeats the page's promises, so it follows the
// same settings: it must not offer free shipping or a local option checkout
// won't give.
func TestShippingMetaDescription(t *testing.T) {
	fifty, zero := 5000, 0
	approved := "Free shipping on orders of $50 or more, plus free local delivery and pickup in the Tri-Cities. Rates, delivery times and our make-it-right policy."
	cases := []struct {
		name  string
		props ShippingProps
		want  string
	}{
		{"shop settings give the approved copy", ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &fifty, LocalDelivery: true, LocalPickup: true}, approved},
		{"delivery off", ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &fifty, LocalPickup: true},
			"Free shipping on orders of $50 or more, plus free pickup in the Tri-Cities. Rates, delivery times and our make-it-right policy."},
		{"pickup off", ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &fifty, LocalDelivery: true},
			"Free shipping on orders of $50 or more, plus free local delivery in the Tri-Cities. Rates, delivery times and our make-it-right policy."},
		{"no local options", ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &fifty},
			"Free shipping on orders of $50 or more. Rates, delivery times and our make-it-right policy."},
		{"no threshold", ShippingProps{RatesKnown: true, FlatRateCents: 600, LocalDelivery: true, LocalPickup: true},
			"Free local delivery and pickup in the Tri-Cities. Rates, delivery times and our make-it-right policy."},
		{"$0 threshold", ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &zero},
			"Free shipping on every order. Rates, delivery times and our make-it-right policy."},
		{"free flat rate", ShippingProps{RatesKnown: true, FreeShippingThresholdCents: &fifty},
			"Free shipping on every order. Rates, delivery times and our make-it-right policy."},
		{"rates unknown names no figures", ShippingProps{FlatRateCents: 600, FreeShippingThresholdCents: &fifty, LocalPickup: true},
			"Free pickup in the Tri-Cities. Rates, delivery times and our make-it-right policy."},
		{"nothing to promise", ShippingProps{RatesKnown: true, FlatRateCents: 600},
			"Shipping rates, delivery times and our make-it-right policy at Rockabilly Roasting Co."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := shippingMetaDescription(c.props)
			assert.Equal(t, c.want, got)
			assert.LessOrEqual(t, len([]rune(got)), 160)
		})
	}
}

// The page's meta and OG descriptions come from shippingMetaDescription, not
// a fixed string.
func TestShippingPageDescriptionFollowsSettings(t *testing.T) {
	fifty := 5000
	var b bytes.Buffer
	props := ShippingProps{RatesKnown: true, FlatRateCents: 600, FreeShippingThresholdCents: &fifty}
	require.NoError(t, ShippingPage(props).Render(context.Background(), &b))
	want := `content="Free shipping on orders of $50 or more. Rates, delivery times and our make-it-right policy."`
	assert.Contains(t, b.String(), `<meta name="description" `+want)
	assert.Contains(t, b.String(), `<meta property="og:description" `+want)
}
