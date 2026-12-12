package storefront

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func renderConfirmed(t *testing.T, props OrderConfirmedProps) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, OrderConfirmedContent(props).Render(context.Background(), &buf))
	return buf.String()
}

func TestOrderConfirmedReferralBlock(t *testing.T) {
	body := renderConfirmed(t, OrderConfirmedProps{
		OrderNumber: "RR-1001",
		Buyer: &OrderConfirmedBuyer{
			Email: "sam@example.com",
			Referral: &OrderConfirmedReferral{
				Link:  "https://shop.example/subscriptions?promo=SAM-7K2Q",
				Offer: "50% off (up to $30) and free shipping",
			},
		},
	})
	assert.Contains(t, body, "Know somebody who&rsquo;d like this?")
	assert.Contains(t, body, "Send them your link. They get 50% off (up to $30) and free shipping on their first order.")
	// Today's rule (terms page): the bag is earned when the friend joins.
	// Item 8 moves it to after their second delivery, and this line with it.
	assert.Contains(t, body, "You get a free bag when they join.")
	assert.Contains(t, body, `value="https://shop.example/subscriptions?promo=SAM-7K2Q"`)
	assert.Contains(t, body, "Copy my link")
}

func TestOrderConfirmedLocalRun(t *testing.T) {
	body := renderConfirmed(t, OrderConfirmedProps{
		OrderNumber: "RR-1002",
		Buyer:       &OrderConfirmedBuyer{Email: "sam@example.com", Local: "Thursday"},
	})
	assert.Contains(t, body, "It rides the van on Thursday.")
	assert.NotContains(t, body, "1 to 3 business days")
	assert.NotContains(t, body, "tracking email", "a van run sends no tracking number")
	assert.NotContains(t, body, "Know somebody", "no referral block outside a signup")
}
