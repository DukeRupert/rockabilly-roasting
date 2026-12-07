package web

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

func TestFreeShippingHint(t *testing.T) {
	threshold := 5000
	cfg := &domain.ShippingConfig{FlatRateCents: 600, FreeShippingThreshold: &threshold}

	t.Run("under threshold names the gap", func(t *testing.T) {
		assert.Equal(t, "You're $32.00 away from free shipping.", freeShippingHint(cfg, 1800, false))
	})
	t.Run("coupon applied says the gap is after the coupon", func(t *testing.T) {
		// $54 cart, 20% off -> $43.20 qualifies; the page shows $54 so the
		// copy has to explain why there is still a gap.
		assert.Equal(t, "You're $6.80 away from free shipping after your coupon.", freeShippingHint(cfg, 4320, true))
	})
	t.Run("at threshold says shipping is free", func(t *testing.T) {
		assert.Equal(t, "Order up! Shipping's on the house.", freeShippingHint(cfg, 5000, true))
	})
	t.Run("no threshold or config says nothing", func(t *testing.T) {
		assert.Empty(t, freeShippingHint(&domain.ShippingConfig{FlatRateCents: 600}, 100, false))
		assert.Empty(t, freeShippingHint(nil, 100, false))
	})
}

// The meter measures what the hint measures, toward the shop's threshold,
// and a coupon that ships free fills it whatever the threshold.
func TestCartShippingMeter(t *testing.T) {
	threshold := 5000
	cfg := &domain.ShippingConfig{FlatRateCents: 600, FreeShippingThreshold: &threshold}
	noThreshold := &domain.ShippingConfig{FlatRateCents: 600}

	tests := []struct {
		name            string
		cfg             *domain.ShippingConfig
		qualifying      int
		couponApplied   bool
		couponShipsFree bool
		want            *storefront.ShippingMeter
	}{
		{"no config, no meter", nil, 1800, false, false, nil},
		{"no threshold, no meter", noThreshold, 1800, false, false, nil},
		{"short of the threshold", cfg, 1800, false, false,
			&storefront.ShippingMeter{ThresholdCents: 5000, TowardCents: 1800, Hint: "You're $32.00 away from free shipping."}},
		{"a coupon counts against the threshold", cfg, 4320, true, false,
			&storefront.ShippingMeter{ThresholdCents: 5000, TowardCents: 4320, Hint: "You're $6.80 away from free shipping after your coupon."}},
		{"at the threshold", cfg, 5000, false, false,
			&storefront.ShippingMeter{ThresholdCents: 5000, TowardCents: 5000, Hint: "Order up! Shipping's on the house."}},
		{"a coupon that ships free fills the bar", cfg, 1800, true, true,
			&storefront.ShippingMeter{TowardCents: 1800, Hint: "Your coupon ships this order free."}},
		{"and does with no threshold set", noThreshold, 1800, true, true,
			&storefront.ShippingMeter{TowardCents: 1800, Hint: "Your coupon ships this order free."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cartShippingMeter(tt.cfg, tt.qualifying, tt.couponApplied, tt.couponShipsFree)
			assert.Equal(t, tt.want, got)
			if got != nil && tt.couponShipsFree {
				assert.Equal(t, 100, got.Percent(), "a free-shipping coupon shows a full bar")
			}
		})
	}
}
