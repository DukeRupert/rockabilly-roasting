package app

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

func TestFriendOfferPhrase(t *testing.T) {
	assert.Equal(t, "half off", friendOfferPhrase(&domain.Discount{Type: domain.DiscountTypePercentage, Value: 50}))
	assert.Equal(t, "20% off", friendOfferPhrase(&domain.Discount{Type: domain.DiscountTypePercentage, Value: 20}))
	assert.Equal(t, "$5.00 off", friendOfferPhrase(&domain.Discount{Type: domain.DiscountTypeFixedAmount, Value: 500}))
}

func TestJoinPhrases(t *testing.T) {
	assert.Equal(t, "Chop Top", joinAnd([]string{"Chop Top"}))
	assert.Equal(t, "Chop Top and Ethiopia", joinAnd([]string{"Chop Top", "Ethiopia"}))
	assert.Equal(t, "A, B and C", joinAnd([]string{"A", "B", "C"}))
	assert.Equal(t, "drip, French press or espresso", joinOr([]string{"drip", "French press", "espresso"}))
	assert.Equal(t, "French press", brewMethodPhrase("french-press"))
	assert.Equal(t, "pour-over", brewMethodPhrase("pour-over"))
}

func TestNextBags(t *testing.T) {
	v1, v2 := uuid.New(), uuid.New()
	day1 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 14)
	lines := []domain.LineItem{{VariantID: v1, UnitPrice: 1620}, {VariantID: v2, UnitPrice: 5832}}
	subs := []domain.Subscription{
		{VariantID: v2, Quantity: 1, NextOrderAt: day2},
		{VariantID: v1, Quantity: 2, NextOrderAt: day1},
	}
	got := nextBags(subs, lines)
	if assert.Len(t, got, 2) {
		assert.Equal(t, day1, got[0].On, "soonest first")
		assert.Equal(t, 3240, got[0].Amount)
		assert.Equal(t, 5832, got[1].Amount)
	}
}

func TestHeadsUpWindow(t *testing.T) {
	loc, _ := time.LoadLocation("America/Los_Angeles")
	// Late evening LA is already tomorrow in UTC; the window still counts
	// from the merchant's day.
	from, to := headsUpWindow(time.Date(2026, 12, 11, 23, 30, 0, 0, loc), loc)
	assert.Equal(t, time.Date(2026, 12, 14, 0, 0, 0, 0, loc), from)
	assert.Equal(t, time.Date(2026, 12, 15, 0, 0, 0, 0, loc), to)
	assert.Equal(t, 1620, planUnitPrice(1800, 10))
	assert.Equal(t, 1800, planUnitPrice(1800, 0))
}
