package storefront

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A seasonal coffee's subscription line reads "While supplies last*", and the
// asterisk links to /terms#seasonal, which says a similar roast replaces it
// once it runs out. Renaming that anchor would silently break the link.
func TestTermsSeasonalAnchor(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, TermsContent(TermsProps{}).Render(context.Background(), &buf))
	html := buf.String()
	assert.Contains(t, html, `id="seasonal"`)
	assert.Contains(t, html, "swap it for a similar roast")
}

func TestSubscribeLineCard_SeasonalNote(t *testing.T) {
	render := func(seasonal bool) string {
		var buf bytes.Buffer
		line := SubscribeLineProps{PlanName: "Weekly", Quantity: 1, ProductTitle: "Holiday Blend", Seasonal: seasonal}
		require.NoError(t, subscribeLineCard(line, false, nil).Render(context.Background(), &buf))
		return buf.String()
	}

	seasonal := render(true)
	assert.Contains(t, seasonal, "While supplies last")
	assert.Contains(t, seasonal, `href="/terms#seasonal"`)

	regular := render(false)
	assert.NotContains(t, regular, "While supplies last")
	assert.NotContains(t, regular, "/terms#seasonal")
}

// The Svelte app reads the flag from the lines JSON on mount.
func TestSubscribeLineProps_SeasonalJSON(t *testing.T) {
	b, err := json.Marshal(SubscribeLineProps{Seasonal: true})
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(b), `"seasonal":true`))
}
