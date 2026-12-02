package storefront

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The promo strip's "*Offer terms" link goes to /terms#offers
// (layouts.promoStrip). Renaming this anchor would silently break that link.
func TestTermsOffersAnchor(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, TermsContent(TermsProps{}).Render(context.Background(), &buf))
	html := buf.String()
	assert.Contains(t, html, `id="offers"`)
	assert.Contains(t, html, "Offers marked with an asterisk (*)")
}
