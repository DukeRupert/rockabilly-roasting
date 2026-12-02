package domain_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

func TestDiscountAmountOff(t *testing.T) {
	cents := func(v int) *int { return &v }
	tests := []struct {
		name     string
		discount domain.Discount
		subtotal int
		want     int
	}{
		{"percentage", domain.Discount{Type: domain.DiscountTypePercentage, Value: 50}, 1800, 900},
		{"percentage under its cap", domain.Discount{Type: domain.DiscountTypePercentage, Value: 50, MaxDiscountCents: cents(3000)}, 1800, 900},
		{"percentage held to its cap", domain.Discount{Type: domain.DiscountTypePercentage, Value: 50, MaxDiscountCents: cents(3000)}, 9600, 3000},
		{"20% held to a $50 cap", domain.Discount{Type: domain.DiscountTypePercentage, Value: 20, MaxDiscountCents: cents(5000)}, 30000, 5000},
		{"fixed amount", domain.Discount{Type: domain.DiscountTypeFixedAmount, Value: 500}, 1800, 500},
		{"fixed amount never more than the subtotal", domain.Discount{Type: domain.DiscountTypeFixedAmount, Value: 2500}, 1800, 1800},
		{"free shipping type takes nothing off the goods", domain.Discount{Type: domain.DiscountTypeFreeShipping}, 1800, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.discount.AmountOff(tt.subtotal))
		})
	}
}
