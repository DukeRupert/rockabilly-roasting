package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSortPlansByInterval(t *testing.T) {
	var plans []SubscriptionPlan
	for _, iv := range []SubscriptionInterval{
		SubscriptionIntervalEvery14Days, SubscriptionIntervalEvery42Days, SubscriptionIntervalEvery30Days,
		SubscriptionIntervalEvery60Days, SubscriptionIntervalEvery7Days, SubscriptionIntervalEvery90Days,
	} {
		plans = append(plans, SubscriptionPlan{Interval: iv, IntervalCount: 1})
	}
	SortPlansByInterval(plans)
	var days []int
	for _, p := range plans {
		days = append(days, SubscriptionIntervalDays(p.Interval, p.IntervalCount))
	}
	assert.Equal(t, []int{7, 14, 30, 42, 60, 90}, days)
}
