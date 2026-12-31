package storefront

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

// A cadence missing from any of these shows the customer "every_42_days", or
// is left off the Daily Grind page.
func TestSixWeekPlanReadsInWords(t *testing.T) {
	six := domain.SubscriptionPlan{Interval: domain.SubscriptionIntervalEvery42Days, IntervalCount: 1}
	month := domain.SubscriptionPlan{Interval: domain.SubscriptionIntervalEvery30Days, IntervalCount: 1}

	assert.Equal(t, "Every 6 weeks", cadenceLabel(six), "product page")
	assert.Equal(t, "Every 6 weeks", intervalLabel(six.Interval), "account")
	assert.Equal(t, "every 6 weeks", CadencePhrase(six.Interval, six.IntervalCount), "subscribe page")
	assert.Equal(t, "You choose: every month or every 6 weeks. Change it whenever you want.",
		grindCadenceAnswer([]domain.SubscriptionPlan{six, month}))
}
