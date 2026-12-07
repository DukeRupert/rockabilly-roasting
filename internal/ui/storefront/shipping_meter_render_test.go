package storefront

import (
	"bytes"
	"html"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShippingMeterFigures(t *testing.T) {
	tests := []struct {
		name          string
		meter         ShippingMeter
		wantPercent   int
		wantRemaining int
	}{
		{"empty basket", ShippingMeter{ThresholdCents: 5000}, 0, 5000},
		{"part way, rounded down", ShippingMeter{ThresholdCents: 5000, TowardCents: 1800}, 36, 3200},
		{"one cent short is not full", ShippingMeter{ThresholdCents: 5000, TowardCents: 4999}, 99, 1},
		{"at the threshold", ShippingMeter{ThresholdCents: 5000, TowardCents: 5000}, 100, 0},
		{"past the threshold stays full", ShippingMeter{ThresholdCents: 5000, TowardCents: 9000}, 100, 0},
		{"no threshold to reach is full", ShippingMeter{TowardCents: 1200}, 100, 0},
		{"a coupon bigger than the basket is empty", ShippingMeter{ThresholdCents: 5000, TowardCents: -300}, 0, 5300},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantPercent, tt.meter.Percent(), "Percent")
			assert.Equal(t, tt.wantRemaining, tt.meter.Remaining(), "Remaining")
		})
	}
}

func renderMeter(t *testing.T, m *ShippingMeter) string {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, shippingMeter(m).Render(t.Context(), &b))
	return b.String()
}

// The meter is the hint over a real progress bar; with no meter there is
// nothing at all.
func TestShippingMeterRender(t *testing.T) {
	assert.Empty(t, renderMeter(t, nil))

	short := renderMeter(t, &ShippingMeter{ThresholdCents: 5000, TowardCents: 1800, Hint: "You're $32.00 away from free shipping."})
	assert.Contains(t, short, `data-testid="free-shipping-meter"`)
	assert.Contains(t, short, html.EscapeString("You're $32.00 away from free shipping."))
	assert.Contains(t, short, `role="progressbar"`)
	assert.Contains(t, short, `aria-label="Toward free shipping"`)
	assert.Contains(t, short, `aria-valuenow="36"`)
	assert.Contains(t, short, `style="width:36%;"`)
	assert.Contains(t, short, "text-rust", "a nudge reads in rust")

	reached := renderMeter(t, &ShippingMeter{ThresholdCents: 5000, TowardCents: 5000, Hint: "Order up! Shipping's on the house."})
	assert.Contains(t, reached, `aria-valuenow="100"`)
	assert.Contains(t, reached, `style="width:100%;"`)
	assert.Contains(t, reached, "font-bold text-ink", "a result reads in bold ink")
	assert.NotContains(t, reached, "text-rust")
}

// The cart summary carries the meter when there is one, and none otherwise.
func TestCartContentShippingMeter(t *testing.T) {
	props := CartPageProps{Subtotal: 1800, Items: []CartItemDisplay{{ProductTitle: "Chop Top", Quantity: 1, UnitPrice: 1800, LineTotal: 1800}}}
	render := func() string {
		var b bytes.Buffer
		require.NoError(t, CartContent(props).Render(t.Context(), &b))
		return b.String()
	}
	assert.NotContains(t, render(), `role="progressbar"`)

	props.FreeShipping = &ShippingMeter{ThresholdCents: 5000, TowardCents: 1800, Hint: "You're $32.00 away from free shipping."}
	page := render()
	assert.Contains(t, page, `role="progressbar"`)
	assert.Contains(t, page, html.EscapeString("You're $32.00 away from free shipping."))
}
