package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrderReminderSkippedOn(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)
	s := (&WholesaleService{}).WithDeliverySchedule(nil, la)

	// The scheduled send: Friday 10am shop time.
	assert.True(t, s.OrderReminderSkippedOn(time.Date(2026, 12, 25, 10, 0, 0, 0, la)), "Christmas Day is skipped")
	assert.False(t, s.OrderReminderSkippedOn(time.Date(2026, 12, 18, 10, 0, 0, 0, la)), "the week before sends")
	assert.False(t, s.OrderReminderSkippedOn(time.Date(2027, 1, 1, 10, 0, 0, 0, la)), "the week after sends")

	// The date is the shop's, not UTC's: 5pm on Christmas Eve in LA is already
	// the 25th in UTC, and must still send.
	assert.False(t, s.OrderReminderSkippedOn(time.Date(2026, 12, 24, 17, 0, 0, 0, la)))
}
