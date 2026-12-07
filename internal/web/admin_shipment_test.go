package web

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLabelBuyAddressMessage(t *testing.T) {
	// The error Shippo returned for ORD-DE459D4B22 on 2026-12-07.
	_, ok := labelBuyAddressMessage(errors.New(`buy rate: shippo transaction status "ERROR": Recipient address invalid: Address not found.`))
	assert.True(t, ok, "an address rejection gets the fix-the-address message")

	_, ok = labelBuyAddressMessage(errors.New(`buy rate: shippo transaction status "ERROR": Rate expired`))
	assert.False(t, ok, "other failures fall through to the refresh-rates path")
}
