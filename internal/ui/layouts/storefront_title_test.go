package layouts

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A title that already names the brand is used as written (the page
// changes doc spells each one out in full); any other gets the brand added
// once, with a pipe.
func TestStorefrontFullTitle(t *testing.T) {
	cases := map[string]string{
		"Cart": "Cart | Rockabilly Roasting Co.",
		"Privacy Policy | Rockabilly Roasting Co.":                           "Privacy Policy | Rockabilly Roasting Co.",
		"Rockabilly Roasting Co. | Coffee Roasted to Order in Kennewick, WA": "Rockabilly Roasting Co. | Coffee Roasted to Order in Kennewick, WA",
	}
	for in, want := range cases {
		assert.Equal(t, want, StorefrontProps{Title: in}.fullTitle(), in)
	}
}

// <title>, og:title and twitter:title all carry the same full title.
func TestStorefrontTitleTagsAgree(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, Storefront(StorefrontProps{Title: "Terms of Service | Rockabilly Roasting Co."}).Render(context.Background(), &buf))
	out := buf.String()
	want := "Terms of Service | Rockabilly Roasting Co."
	assert.Contains(t, out, "<title>"+want+"</title>")
	assert.Contains(t, out, `<meta property="og:title" content="`+want+`">`)
	assert.Contains(t, out, `<meta name="twitter:title" content="`+want+`">`)
	assert.Equal(t, 1, strings.Count(out, "Rockabilly Roasting Co.</title>"))
}
