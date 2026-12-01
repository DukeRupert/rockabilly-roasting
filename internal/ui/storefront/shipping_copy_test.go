package storefront

import (
	"testing"

	"github.com/stretchr/testify/assert"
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

	t.Run("settings unavailable names no figures", func(t *testing.T) {
		got := shippingRatesCopy(ShippingProps{FlatRateCents: 600, FreeShippingThresholdCents: &threshold})
		assert.Equal(t, "Your shipping cost is shown at checkout before you pay.", got)
	})
}
