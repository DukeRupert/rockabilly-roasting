package storefront

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// Only the chosen roasts wear the "Gift pick" sticker; the rest of the grid
// stays bare so the sticker still means something.
func TestProductCardGiftPick(t *testing.T) {
	render := func(slug string) string {
		t.Helper()
		var buf bytes.Buffer
		card := ProductCard{Product: domain.Product{Slug: slug, Title: "Roast"}}
		require.NoError(t, productCardPaper(card).Render(context.Background(), &buf))
		return buf.String()
	}
	const sticker = `<span aria-hidden="true">★</span> Gift pick`
	for _, slug := range []string{"2-stroke", "chop-top"} {
		assert.Contains(t, render(slug), sticker, slug)
	}
	for _, slug := range []string{"cascadia", "ethiopia", ""} {
		assert.NotContains(t, render(slug), sticker, slug)
	}
}
