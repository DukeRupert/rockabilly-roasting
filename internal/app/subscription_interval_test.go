package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

// nextPeriodEnd falls back to 30 days for an interval it doesn't know, so an
// interval missing from it bills on the wrong day without an error. The date it
// gives has to match the days the customer is told.
func TestNextPeriodEndMatchesStatedDays(t *testing.T) {
	start := time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC)
	for interval, days := range map[domain.SubscriptionInterval]int{
		domain.SubscriptionIntervalEvery7Days:  7,
		domain.SubscriptionIntervalEvery14Days: 14,
		domain.SubscriptionIntervalEvery21Days: 21,
		domain.SubscriptionIntervalEvery30Days: 30,
		domain.SubscriptionIntervalEvery42Days: 42,
		domain.SubscriptionIntervalEvery60Days: 60,
		domain.SubscriptionIntervalEvery90Days: 90,
	} {
		assert.Equal(t, start.AddDate(0, 0, days), nextPeriodEnd(start, interval, 1), "billed: %s", interval)
		assert.Equal(t, days, intervalDays(interval, 1), "stated: %s", interval)
	}
}
