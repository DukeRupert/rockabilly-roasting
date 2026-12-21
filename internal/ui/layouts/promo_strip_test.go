package layouts

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

func renderPromoStrip(t *testing.T, banners ...domain.PromoBanner) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, promoStrip(banners, nil).Render(context.Background(), &buf))
	return buf.String()
}

// A banner with an asterisk gets a link to the offer limits on the terms page;
// lines without one don't, so the strip never shows a stray "*Offer terms".
func TestPromoStripOfferTermsLink(t *testing.T) {
	plain := domain.PromoBanner{Text: "Free bag with code BAG", Href: "/shop"}
	starred := domain.PromoBanner{Text: "50% off* your first box with code WELCOME50", Href: "/subscribe"}

	assert.NotContains(t, renderPromoStrip(t, plain), "/terms#offers")

	// Starred first and last, so checking only one end of the list fails.
	for _, banners := range [][]domain.PromoBanner{{starred, plain}, {plain, starred}} {
		html := renderPromoStrip(t, banners...)
		assert.Contains(t, html, `href="/terms#offers"`)
		assert.Contains(t, html, "*Offer terms")
		// Boosted, the link would inherit the body's show:window:top and
		// land at the top of the terms page instead of on #offers.
		assert.Contains(t, html, `href="/terms#offers" hx-boost="false"`)
	}
}

// The holiday cutoff line sits in its own labelled landmark, with the stars
// hidden from screen readers so the line reads as plain text.
func TestHolidayCutoffBar(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, holidayCutoffBar().Render(context.Background(), &buf))
	html := buf.String()
	assert.Contains(t, html, `aria-label="Holiday shipping"`)
	assert.Contains(t, html, "Order by Dec 17 for Christmas delivery")
	assert.Contains(t, html, `<span class="text-candle" aria-hidden="true">★</span>`)
}
