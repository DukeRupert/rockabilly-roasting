package web

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

// "Then $X plus shipping every …, starting …": one sentence per plan in the
// box, in the order the plans first appear, amounts summed per plan, and
// never today's first-order code (the line subtotals don't carry it).
func TestSubscribeRenewalsGroupByPlan(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	twoWeeks := &domain.SubscriptionPlan{ID: uuid.New(), Interval: domain.SubscriptionIntervalEvery14Days, IntervalCount: 1}
	monthly := &domain.SubscriptionPlan{ID: uuid.New(), Interval: domain.SubscriptionIntervalEvery30Days, IntervalCount: 1}
	signup := []signupLine{{plan: monthly}, {plan: twoWeeks}, {plan: monthly}}
	lines := []subscribeLineResponse{
		{PlanID: monthly.ID.String(), Subtotal: 1620},
		{PlanID: twoWeeks.ID.String(), Subtotal: 5832},
		{PlanID: monthly.ID.String(), Subtotal: 3240},
	}
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, la)
	next := func(from time.Time, p *domain.SubscriptionPlan) time.Time {
		if p == monthly {
			return time.Date(2027, 1, 11, 2, 0, 0, 0, la)
		}
		return time.Date(2026, 12, 26, 2, 0, 0, 0, la)
	}

	got := subscribeRenewals(signup, lines, now, next, la)
	assert.Equal(t, []subscribeRenewalResponse{
		{PlanID: monthly.ID.String(), Every: "every month", Starts: "Jan 11, 2027", Amount: 4860},
		{PlanID: twoWeeks.ID.String(), Every: "every 2 weeks", Starts: "Dec 26, 2026", Amount: 5832},
	}, got)
}

// The date is the shop's day, not UTC's: 2am in Los Angeles is 10am UTC on
// the same day, but 11pm LA on the 25th is the 26th in UTC.
func TestSubscribeRenewalsDateInTheShopsZone(t *testing.T) {
	la, _ := time.LoadLocation("America/Los_Angeles")
	p := &domain.SubscriptionPlan{ID: uuid.New(), Interval: domain.SubscriptionIntervalEvery14Days, IntervalCount: 1}
	late := func(time.Time, *domain.SubscriptionPlan) time.Time { return time.Date(2026, 12, 25, 23, 0, 0, 0, la) }
	got := subscribeRenewals([]signupLine{{plan: p}}, []subscribeLineResponse{{PlanID: p.ID.String(), Subtotal: 1}}, time.Now(), late, la)
	assert.Equal(t, "Dec 25, 2026", got[0].Starts)
}
