package layouts

import (
	"bytes"
	"context"
	"testing"

	"github.com/a-h/templ"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func renderHead(t *testing.T, props StorefrontProps) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, Storefront(props).Render(templ.WithChildren(context.Background(), templ.NopComponent), &buf))
	return buf.String()
}

// SEO step 45: every page shares a 1200x630 photo, never the 800x800 logo,
// and og:image is absolute, since social sites can't resolve a relative path.
func TestShareImage(t *testing.T) {
	html := renderHead(t, StorefrontProps{Title: "Terms"})
	assert.Contains(t, html, `<meta property="og:image" content="https://rockabillyroasting.com/static/share/share-default-1200x630.jpg">`)
	assert.Contains(t, html, `<meta property="og:image:width" content="1200">`)
	assert.Contains(t, html, `<meta name="twitter:image" content="https://rockabillyroasting.com/static/share/share-default-1200x630.jpg">`)
	assert.Contains(t, html, `<meta name="twitter:card" content="summary_large_image">`)
	assert.NotContains(t, html, "rockabilly-logo.png\">", "a page still shares the logo")

	html = renderHead(t, StorefrontProps{OGImage: ShareImageHome})
	assert.Contains(t, html, `<meta property="og:image" content="https://rockabillyroasting.com/static/share/share-home-1200x630.jpg">`)

	// A product photo is already absolute and its size isn't known.
	html = renderHead(t, StorefrontProps{OGImage: "https://cdn.example.com/bag.jpg"})
	assert.Contains(t, html, `<meta property="og:image" content="https://cdn.example.com/bag.jpg">`)
	assert.NotContains(t, html, "og:image:width")
}

// The new favicon set shows only if no SVG icon outranks it.
func TestFaviconLinks(t *testing.T) {
	html := renderHead(t, StorefrontProps{})
	assert.Contains(t, html, `<link rel="icon" href="/favicon.ico" sizes="32x32">`)
	assert.NotContains(t, html, `type="image/svg+xml"`)
}
