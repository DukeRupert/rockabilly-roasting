package web

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLabelBuyAddressMessage(t *testing.T) {
	tests := []struct {
		name string
		err  string
		want bool
	}{
		// The error Shippo returned for ORD-DE459D4B22 on 2026-12-07.
		{"recipient not found", `buy rate: shippo transaction status "ERROR": Recipient address invalid: Address not found.`, true},
		{"recipient field named", `shippo: create transaction: 400: {"address_to": ["This field is invalid."]}`, true},
		{"sender rejected", `buy rate: shippo transaction status "ERROR": Sender address invalid: Address not found.`, false},
		{"origin field named", `shippo: create transaction: 400: {"address_from": ["This field is invalid."]}`, false},
		{"network error", `buy rate: dial tcp: connect: cannot assign requested address`, false},
		{"rate expired", `buy rate: shippo transaction status "ERROR": Rate expired`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, ok := labelBuyAddressMessage(errors.New(tt.err))
			assert.Equal(t, tt.want, ok)
			if tt.want {
				assert.Contains(t, msg, "Edit address")
			} else {
				assert.Empty(t, msg)
			}
		})
	}
}
