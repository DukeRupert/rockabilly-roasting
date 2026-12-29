package web

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dukerupert/hiri/internal/domain"
)

func strPtr(s string) *string { return &s }

// Production tags decaf with is-decaf (boolean) and Rev It Up with brew-methods
// ["espresso"]; the storefront read caffeine-level, so DECAF showed nowhere.
func TestBuildCoffeeAttrsReadsProductionTags(t *testing.T) {
	cascadia := buildCoffeeAttrs([]domain.ProductAttributeValue{
		{KeySlug: "roast-level", Value: strPtr("medium")},
		{KeySlug: "is-decaf", Value: strPtr("true")},
		{KeySlug: "brew-methods", Values: []string{"espresso", "drip", "pour-over", "french-press"}},
	})
	if assert.NotNil(t, cascadia) {
		assert.True(t, cascadia.IsDecaf, "is-decaf=true is decaf")
		assert.False(t, cascadia.IsWhiteCoffee)
		assert.False(t, cascadia.IsEspressoOnly, "Cascadia brews many ways")
	}

	revItUp := buildCoffeeAttrs([]domain.ProductAttributeValue{
		{KeySlug: "is-decaf", Value: strPtr("false")},
		{KeySlug: "is-white-coffee", Value: strPtr("true")},
		{KeySlug: "brew-methods", Values: []string{"espresso"}},
	})
	if assert.NotNil(t, revItUp) {
		assert.False(t, revItUp.IsDecaf, "is-decaf=false is not decaf")
		assert.True(t, revItUp.IsEspressoOnly)
		assert.True(t, revItUp.IsWhiteCoffee)
	}

	legacy := buildCoffeeAttrs([]domain.ProductAttributeValue{{KeySlug: "caffeine-level", Value: strPtr("decaf")}})
	if assert.NotNil(t, legacy) {
		assert.True(t, legacy.IsDecaf, "the older caffeine-level key still works")
	}
}

func TestEspressoOnly(t *testing.T) {
	assert.False(t, espressoOnly(nil))
	assert.True(t, espressoOnly([]string{"espresso"}))
	assert.True(t, espressoOnly([]string{" Espresso "}))
	assert.False(t, espressoOnly([]string{"espresso", "drip"}))
	assert.False(t, espressoOnly([]string{"drip"}))
}

func TestBagSizeLabel(t *testing.T) {
	assert.Equal(t, "12oz", bagSizeLabel([]string{"12oz", "whole bean"}))
	assert.Equal(t, "1lb", bagSizeLabel([]string{"espresso", "1lb"}), "labels come back in no fixed order")
	assert.Equal(t, "5 lb", bagSizeLabel([]string{"5 lb"}))
	assert.Equal(t, "", bagSizeLabel([]string{"whole bean"}))
	assert.Equal(t, "", bagSizeLabel(nil))
}
