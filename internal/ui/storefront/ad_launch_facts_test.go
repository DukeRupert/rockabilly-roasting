package storefront

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// The ads launch spec (docs/ads-launch-TODO.md, SEO steps 18 and 23) wants one
// ship-time and freshness story everywhere: roasted to order, out in 1 to 3
// business days, 10% on every cadence. These phrases told a different one and
// were taken out on 2026-12-11. "Fresh Weekly" was a stamp on product and home
// images that Kagen never confirmed; the stamp now says "Roasted to order". The wholesale page's "48 hours for anything
// over 300 lb" is a lead time, not a ship time, so the ban is on "within 48
// hours" rather than "48 hours".
var bannedStorefrontPhrases = []string{
	"roasted daily",
	"roast daily",
	"fresh daily",
	"within 48 hours",
	"let it rest",
	"week old",
	"day we ship",
	"up to 10%",
	"fresh weekly",
}

func TestStorefrontTemplatesTellOneFreshnessStory(t *testing.T) {
	files, err := filepath.Glob("*.templ")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	layouts, err := filepath.Glob("../layouts/*.templ")
	require.NoError(t, err)
	files = append(files, layouts...)

	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		text := strings.ToLower(string(b))
		for _, phrase := range bannedStorefrontPhrases {
			assert.False(t, strings.Contains(text, phrase), "%s still says %q", f, phrase)
		}
	}
}

// Step 23: the two help guides customers read before buying must match the
// live numbers: 10% on every cadence, and sizes of 12oz, 3 lb and 5 lb.
func TestHelpGuidesQuoteLiveNumbers(t *testing.T) {
	banned := append([]string{"15%", "save you more", "2 lb", "2lb"}, bannedStorefrontPhrases...)
	for _, name := range []string{"subscriptions.md", "shopping.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "guide", "storefront", name))
		require.NoError(t, err)
		text := strings.ToLower(string(b))
		for _, phrase := range banned {
			assert.False(t, strings.Contains(text, phrase), "%s still says %q", name, phrase)
		}
	}
}

func TestSubscribeSaveLabel(t *testing.T) {
	plan := func(pct int) domain.SubscriptionPlan { return domain.SubscriptionPlan{DiscountPct: pct} }

	// Every plan the same: say the number once, no "up to".
	assert.Equal(t, "Save 10%", subscribeSaveLabel([]domain.SubscriptionPlan{plan(10), plan(10), plan(10)}))
	// Plans that differ: the top rate, with "up to", so no cadence over-promises.
	assert.Equal(t, "Save up to 15%", subscribeSaveLabel([]domain.SubscriptionPlan{plan(10), plan(15)}))
	assert.Equal(t, "Save up to 10%", subscribeSaveLabel([]domain.SubscriptionPlan{plan(0), plan(10)}))
}
