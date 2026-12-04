package storefront

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/docs"
	"github.com/dukerupert/hiri/internal/platform/help"
)

// Search engines cut descriptions off at about 160 characters; step 9 of
// the SEO steps doc makes that a hard limit.
func TestSEODescriptionsFitSnippet(t *testing.T) {
	for name, table := range map[string]map[string]pageSEO{"product": productSEO, "help": helpArticleSEO} {
		for slug, s := range table {
			assert.LessOrEqual(t, len([]rune(s.Description)), 160, "%s %s description is too long", name, slug)
		}
	}
}

// Every title in the tables names the brand, so the layout uses it as
// written rather than adding the brand a second time.
func TestSEOTitlesCarryBrand(t *testing.T) {
	for name, table := range map[string]map[string]pageSEO{"product": productSEO, "help": helpArticleSEO} {
		for slug, s := range table {
			if s.Title == "" {
				continue // keeps the page's current title
			}
			assert.Contains(t, s.Title, "Rockabilly Roasting Co.", "%s %s", name, slug)
		}
	}
}

// Rev It Up's new title claims "white coffee" and Cascadia's copy claims
// "organic and fair trade", which Kagen has not confirmed. Rev It Up keeps
// its current title and Cascadia stays out until he does.
func TestSEOHoldsUnconfirmedClaims(t *testing.T) {
	_, ok := productSEO["cascadia"]
	assert.False(t, ok, "cascadia has unconfirmed claims in its doc copy")
	assert.Empty(t, productSEO["rev-it-up"].Title, "rev-it-up's doc title says white coffee")
	for slug, s := range productSEO {
		for _, claim := range []string{"white coffee", "organic", "fair trade", "WAITING"} {
			assert.NotContains(t, strings.ToLower(s.Title+" "+s.Description), strings.ToLower(claim), slug)
		}
	}
}

// Every storefront help article has a search title, and none uses a double
// hyphen (step 9: help page titles use a colon).
func TestHelpArticleTitles(t *testing.T) {
	reg, err := help.New(docs.GuideFS)
	require.NoError(t, err)
	arts := reg.TOC("storefront")
	require.NotEmpty(t, arts)
	for _, a := range arts {
		title := helpArticleTitle(a.Slug, a.Title)
		_, ok := helpArticleSEO[a.Slug]
		assert.True(t, ok, "help article %q has no search title", a.Slug)
		assert.NotContains(t, title, " - ", a.Slug)
		assert.NotContains(t, title, "--", a.Slug)
	}
	assert.Equal(t, "Brewing: Help", helpArticleTitle("not-in-table", "Brewing"))
}

func TestProductSEOFallsBack(t *testing.T) {
	assert.Equal(t, "Ethiopia Light Roast Coffee, Single Origin | Rockabilly Roasting Co.", productPageTitle("ethiopia", "Ethiopia"))
	assert.Equal(t, "Cascadia", productPageTitle("cascadia", "Cascadia"))
	// rev-it-up has a description but keeps its own title.
	assert.Equal(t, "Rev It Up", productPageTitle("rev-it-up", "Rev It Up"))
	assert.Equal(t, "db description", productPageDescription("cascadia", "db description"))
}

// An entry with only a title, or only a description, keeps the page's own
// value for the other. No live entry is half-filled, so the test adds its own.
func TestSEOEmptyFieldsFallBack(t *testing.T) {
	productSEO["zz-title-only"] = pageSEO{Title: "T | Rockabilly Roasting Co."}
	productSEO["zz-desc-only"] = pageSEO{Description: "D"}
	helpArticleSEO["zz-title-only"] = pageSEO{Title: "T | Help | Rockabilly Roasting Co."}
	helpArticleSEO["zz-desc-only"] = pageSEO{Description: "D"}
	t.Cleanup(func() {
		delete(productSEO, "zz-title-only")
		delete(productSEO, "zz-desc-only")
		delete(helpArticleSEO, "zz-title-only")
		delete(helpArticleSEO, "zz-desc-only")
	})

	assert.Equal(t, "db description", productPageDescription("zz-title-only", "db description"))
	assert.Equal(t, "DB Title", productPageTitle("zz-desc-only", "DB Title"))
	assert.Equal(t, "Help: Brewing", helpArticleDescription("zz-title-only", "Brewing"))
	assert.Equal(t, "Brewing: Help", helpArticleTitle("zz-desc-only", "Brewing"))
}
