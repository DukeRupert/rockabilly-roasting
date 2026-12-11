package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// The pay step says "starting [date]", so the preview must land on the day
// signup books: the period end, snapped to the renewal anchor.
func TestNextRenewalDateMatchesWhatSignupBooks(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)
	s := (&SubscriptionService{}).WithRenewalAnchor(la, 2)
	plan := &domain.SubscriptionPlan{Interval: domain.SubscriptionIntervalEvery14Days, IntervalCount: 1}

	// Afternoon signup: 2am on day 14 has passed, so day 15.
	afternoon := time.Date(2026, 12, 11, 15, 0, 0, 0, la)
	assert.Equal(t, time.Date(2026, 12, 26, 2, 0, 0, 0, la), s.NextRenewalDate(afternoon, plan))
	assert.Equal(t, s.anchorRenewal(nextPeriodEnd(afternoon, plan.Interval, plan.IntervalCount)), s.NextRenewalDate(afternoon, plan), "the same arithmetic as createSubscriptionRecord")

	// Before the anchor hour: day 14 itself.
	early := time.Date(2026, 12, 11, 1, 0, 0, 0, la)
	assert.Equal(t, time.Date(2026, 12, 25, 2, 0, 0, 0, la), s.NextRenewalDate(early, plan))
}
