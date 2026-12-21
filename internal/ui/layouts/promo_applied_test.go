package layouts

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

func intPtr(n int) *int { return &n }

// The spec's offer strip lines (1A, "Offer strip"), built from the discount.
func TestAppliedOfferLine(t *testing.T) {
	pacific, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)
	// Staff picked Dec 31: stored as the first instant of Jan 1, Pacific.
	endsDec31 := time.Date(2027, 1, 1, 0, 0, 0, 0, pacific)

	welcome := domain.Discount{
		Type: domain.DiscountTypePercentage, Value: 50, MaxDiscountCents: intPtr(3000),
		AppliesTo: domain.DiscountAppliesToSubscriptionSignup, ExpiresAt: &endsDec31,
	}

	t.Run("welcome", func(t *testing.T) {
		assert.Equal(t,
			"Code WELCOME50 applied. Half off your first Daily Grind order, up to $30 off. Ends 12/31.",
			appliedOfferLine(&AppliedOffer{Code: "WELCOME50", Discount: welcome, Loc: pacific}))
	})

	t.Run("the end date is read in merchant time", func(t *testing.T) {
		// The stored instant is Jan 1 08:00 UTC. Read in UTC, the day before
		// it is still Jan 1, a day late.
		assert.Contains(t, appliedOfferLine(&AppliedOffer{Code: "W", Discount: welcome, Loc: pacific}), "Ends 12/31.")
		assert.Contains(t, appliedOfferLine(&AppliedOffer{Code: "W", Discount: welcome, Loc: time.UTC}), "Ends 1/1.")
	})

	t.Run("members' cart code", func(t *testing.T) {
		endsDec21 := time.Date(2026, 12, 22, 0, 0, 0, 0, pacific)
		gift := domain.Discount{
			Type: domain.DiscountTypePercentage, Value: 20, MaxDiscountCents: intPtr(5000),
			AppliesTo: domain.DiscountAppliesToOneTime, Eligibility: domain.DiscountEligibilitySubscribers,
			ExpiresAt: &endsDec21,
		}
		assert.Equal(t,
			"Code GIFT20 applied. 20% off one extra order, up to $50 off. Ends 12/21.",
			appliedOfferLine(&AppliedOffer{Code: "GIFT20", Discount: gift, Loc: pacific}))
	})

	t.Run("referral names the member, code last, no end date", func(t *testing.T) {
		ref := welcome
		ref.ExpiresAt = nil
		ref.IsReferral = true
		assert.Equal(t,
			"Dana sent you. Half off your first Daily Grind order, up to $30 off. Code DANA-X7 applied.",
			appliedOfferLine(&AppliedOffer{Code: "DANA-X7", Discount: ref, Referrer: "Dana"}))
		assert.True(t, strings.HasPrefix(
			appliedOfferLine(&AppliedOffer{Code: "DANA-X7", Discount: ref}), "A friend sent you. "))
	})

	t.Run("a fixed amount, open to anyone", func(t *testing.T) {
		d := domain.Discount{Type: domain.DiscountTypeFixedAmount, Value: 750, AppliesTo: domain.DiscountAppliesToOneTime}
		assert.Equal(t, "Code TAKE5 applied. $7.50 off your order.",
			appliedOfferLine(&AppliedOffer{Code: "TAKE5", Discount: d}))
	})

	t.Run("a minimum order is stated", func(t *testing.T) {
		d := domain.Discount{Type: domain.DiscountTypePercentage, Value: 20, MinimumOrderCents: intPtr(5000),
			AppliesTo: domain.DiscountAppliesToOneTime}
		assert.Equal(t, "Code BIGBAG applied. 20% off your order of $50 or more.",
			appliedOfferLine(&AppliedOffer{Code: "BIGBAG", Discount: d}))
		d.MaxDiscountCents = intPtr(2500)
		assert.Equal(t, "Code BIGBAG applied. 20% off your order of $50 or more, up to $25 off.",
			appliedOfferLine(&AppliedOffer{Code: "BIGBAG", Discount: d}))
	})

	t.Run("no offer, no line", func(t *testing.T) {
		assert.Empty(t, appliedOfferLine(nil))
	})
}

// The applied line leads the strip and stands in for staff's line for the
// same discount; other offers stay.
func TestPromoStripAppliedLine(t *testing.T) {
	welcomeID, giftID := uuid.New(), uuid.New()
	banners := []domain.PromoBanner{
		{DiscountID: welcomeID, Text: "Staff welcome line", Href: "/subscriptions?promo=WELCOME50"},
		{DiscountID: giftID, Text: "Staff gift line", Href: "/catalog?promo=GIFT20", CheckoutCode: "GIFT20"},
	}
	applied := &AppliedOffer{Code: "WELCOME50", Discount: domain.Discount{
		ID: welcomeID, Type: domain.DiscountTypePercentage, Value: 50,
		AppliesTo: domain.DiscountAppliesToSubscriptionSignup,
	}}

	var buf bytes.Buffer
	require.NoError(t, promoStrip(banners, applied).Render(context.Background(), &buf))
	html := buf.String()

	assert.Contains(t, html, `<li data-applied-offer>Code WELCOME50 applied. Half off your first Daily Grind order.</li>`)
	assert.NotContains(t, html, "Staff welcome line")
	assert.Contains(t, html, "Staff gift line")
	assert.Less(t, strings.Index(html, "data-applied-offer"), strings.Index(html, "Staff gift line"), "applied line first")

	t.Run("the applied line alone still makes a strip", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, promoStrip(nil, applied).Render(context.Background(), &buf))
		assert.Contains(t, buf.String(), `aria-label="Current offers"`)
	})
}
