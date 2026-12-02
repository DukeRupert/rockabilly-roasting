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
	require.NoError(t, promoStrip(banners).Render(context.Background(), &buf))
	return buf.String()
}

// A banner with an asterisk gets a link to the offer limits on the terms page;
// lines without one don't, so the strip never shows a stray "*Offer terms".
func TestPromoStripOfferTermsLink(t *testing.T) {
	plain := domain.PromoBanner{Text: "Free bag with code BAG", Href: "/shop"}
	starred := domain.PromoBanner{Text: "50% off* your first box with code WELCOME50", Href: "/subscribe"}

	assert.NotContains(t, renderPromoStrip(t, plain), "/terms#offers")

	html := renderPromoStrip(t, plain, starred)
	assert.Contains(t, html, `href="/terms#offers"`)
	assert.Contains(t, html, "*Offer terms")
}
