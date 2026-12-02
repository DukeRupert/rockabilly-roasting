package web

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A code that also ships free waives shipping at cart checkout too, and
// there is no threshold left to nudge the shopper toward.
func TestCheckoutPaymentIntent_FreeShippingCoupon(t *testing.T) {
	f := newCheckoutCouponFixture(t)
	d, fake := newCheckoutPaymentDeps(t)
	withShippingThreshold(t, d, 600, 100000)

	plain := decodeCheckoutIntentResponse(t, f.postIntent(t, d, ""))
	require.Equal(t, 600, plain.ShippingTotal, "the code doesn't ship free yet")

	_, err := testPool.Exec(context.Background(),
		`UPDATE discounts SET free_shipping = true
		 WHERE id = (SELECT discount_id FROM coupon_codes WHERE code = $1)`, f.code)
	require.NoError(t, err)

	w := f.postIntent(t, d, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	free := decodeCheckoutIntentResponse(t, w)
	assert.Zero(t, free.ShippingTotal)
	assert.Equal(t, "Free shipping", free.ShippingLabel)
	assert.Nil(t, free.FreeShippingRemaining, "nothing left to spend toward")
	assert.Equal(t, 500, free.DiscountTotal, "the discount itself still applies")
	assert.EqualValues(t, free.Amount, fake.createdIntents[len(fake.createdIntents)-1].AmountCents)
}
