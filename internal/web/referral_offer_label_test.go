package web

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

// The referral card says what a friend actually gets, cap and free
// shipping included, so it never promises more than checkout gives.
func TestReferralOfferLabel(t *testing.T) {
	cents := func(v int) *int { return &v }
	tests := []struct {
		name string
		d    domain.Discount
		want string
	}{
		{"percentage", domain.Discount{Type: domain.DiscountTypePercentage, Value: 50}, "50% off"},
		{"capped", domain.Discount{Type: domain.DiscountTypePercentage, Value: 50, MaxDiscountCents: cents(3000)}, "50% off (up to $30)"},
		{"capped and ships free", domain.Discount{Type: domain.DiscountTypePercentage, Value: 50, MaxDiscountCents: cents(3000), FreeShipping: true}, "50% off (up to $30) and free shipping"},
		{"fixed amount", domain.Discount{Type: domain.DiscountTypeFixedAmount, Value: 750}, "$7.50 off"},
		{"fixed amount ignores a stray cap", domain.Discount{Type: domain.DiscountTypeFixedAmount, Value: 500, MaxDiscountCents: cents(300)}, "$5 off"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, referralOfferLabel(&tt.d))
		})
	}
}
