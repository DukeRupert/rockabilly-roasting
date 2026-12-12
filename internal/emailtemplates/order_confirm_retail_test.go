package emailtemplates

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func renderConfirm(t *testing.T, d OrderConfirmData) (string, string) {
	t.Helper()
	r, err := New(time.UTC)
	require.NoError(t, err)
	html, text, err := r.Render("order_confirm", d)
	require.NoError(t, err)
	return html, text
}

func TestOrderConfirmRetailWording(t *testing.T) {
	base := OrderConfirmData{
		CustomerName: "Sam", OrderNumber: "ORD-1", Retail: true, Coffees: "Chop Top and Ethiopia",
		StoreName: "Rockabilly Roasting Co.", StoreURL: "https://example.com",
		AccountURL: "https://example.com/account/subscriptions",
	}

	t.Run("a one-time order", func(t *testing.T) {
		html, text := renderConfirm(t, base)
		assert.Contains(t, text, "Thanks for the order. Here's what happens next.")
		assert.Contains(t, text, "We roast your Chop Top and Ethiopia. It ships within 1 to 3 business days, and you'll get a tracking email the moment it leaves.")
		assert.Contains(t, text, "Kagen\nRockabilly Roasting Co.")
		assert.Contains(t, html, "You&rsquo;re in.")
		assert.NotContains(t, text, "Your next bag", "not a new member")
		assert.NotContains(t, text, "Know somebody")
	})

	t.Run("a new member", func(t *testing.T) {
		d := base
		d.NextBags = []NextBagData{{On: time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC), Amount: 1620}}
		d.ReferralLink = "https://example.com/subscriptions?promo=SAM-7K2Q"
		d.ReferralOffer = "50% off (up to $30) and free shipping"
		html, text := renderConfirm(t, d)
		assert.Contains(t, text, "Your next bag is set for December 26, 2026 at $16.20 plus shipping.")
		assert.Contains(t, text, "Skip, swap or pause anytime from your account: https://example.com/account/subscriptions")
		assert.Contains(t, text, "Know somebody who'd like this? Send them your link: https://example.com/subscriptions?promo=SAM-7K2Q")
		assert.Contains(t, text, "They get 50% off (up to $30) and free shipping on their first order. You get a free bag when they join.")
		assert.Contains(t, html, `href="https://example.com/subscriptions?promo=SAM-7K2Q"`)
	})

	t.Run("local delivery and pickup don't say it ships", func(t *testing.T) {
		d := base
		d.DeliveryDate = "Thursday, December 17"
		_, text := renderConfirm(t, d)
		assert.Contains(t, text, "It rides the van on Thursday, December 17.")
		assert.NotContains(t, text, "1 to 3 business days")

		d = base
		d.Pickup = true
		_, text = renderConfirm(t, d)
		assert.Contains(t, text, "we'll email you when it's waiting at the shop.")
		assert.NotContains(t, text, "tracking email")
	})

	t.Run("wholesale keeps its wording", func(t *testing.T) {
		d := base
		d.Retail = false
		html, text := renderConfirm(t, d)
		assert.Contains(t, text, "Order Confirmed — ORD-1")
		assert.Contains(t, text, "Thanks for your order. Here's what we've got:")
		assert.NotContains(t, text, "Kagen")
		assert.NotContains(t, html, "You&rsquo;re in.")
	})
}
