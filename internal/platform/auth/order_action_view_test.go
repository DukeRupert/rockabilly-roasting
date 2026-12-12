package auth

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfirmationViewTokenIsShortLivedAndScoped(t *testing.T) {
	s := NewOrderActionSigner("secret")
	id := uuid.New()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	tok := s.SignFor(OrderActionViewConfirmation, id, now, ConfirmationViewTTL)

	got, err := s.Verify(tok, OrderActionViewConfirmation, now.Add(23*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, id, got)

	_, err = s.Verify(tok, OrderActionViewConfirmation, now.Add(25*time.Hour))
	assert.ErrorIs(t, err, ErrOrderActionTokenExpired, "a day, not the emailed links' two weeks")

	_, err = s.Verify(tok, OrderActionSwitchToPickup, now)
	assert.ErrorIs(t, err, ErrInvalidOrderActionToken, "can't stand in for an emailed action")

	assert.Empty(t, NewOrderActionSigner("").SignFor(OrderActionViewConfirmation, id, now, ConfirmationViewTTL))
}
