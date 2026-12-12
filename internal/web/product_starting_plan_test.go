package web

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

// The first-bag price is figured on the plan the dropdown starts on: the
// members' favourite, else every 2 weeks, else the first plan.
func TestStartingPlanPct(t *testing.T) {
	monthly := domain.SubscriptionPlan{ID: uuid.New(), Interval: domain.SubscriptionIntervalEvery30Days, DiscountPct: 5}
	twoWeeks := domain.SubscriptionPlan{ID: uuid.New(), Interval: domain.SubscriptionIntervalEvery14Days, DiscountPct: 10}
	weekly := domain.SubscriptionPlan{ID: uuid.New(), Interval: domain.SubscriptionIntervalEvery7Days, DiscountPct: 15}
	plans := []domain.SubscriptionPlan{monthly, twoWeeks, weekly}

	assert.Equal(t, 15, startingPlanPct(plans, weekly.ID), "the favourite")
	assert.Equal(t, 10, startingPlanPct(plans, uuid.Nil), "no favourite: every 2 weeks, not the first")
	assert.Equal(t, 5, startingPlanPct([]domain.SubscriptionPlan{monthly, weekly}, uuid.Nil), "no 2-week plan: the first")
	assert.Equal(t, 0, startingPlanPct(nil, uuid.Nil))
}
