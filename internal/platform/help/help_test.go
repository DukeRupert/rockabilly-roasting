package help_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/docs"
	"github.com/dukerupert/hiri/internal/platform/help"
)

var (
	hrefRE = regexp.MustCompile(`href="([^"]*)"`)
	idRE   = regexp.MustCompile(`<h[1-6] id="([^"]+)"`)
)

// Links between guides, and to sections within them, have to land somewhere in
// the app as well as on GitHub.
func TestGuideLinksResolve(t *testing.T) {
	reg, err := help.New(docs.GuideFS)
	require.NoError(t, err)
	for _, audience := range []string{"admin", "storefront", "wholesale"} {
		for _, art := range reg.TOC(audience) {
			for _, m := range hrefRE.FindAllStringSubmatch(string(art.HTML), -1) {
				href := m[1]
				if strings.HasPrefix(href, "/") || strings.Contains(href, ":") || strings.HasPrefix(href, "..") {
					continue
				}
				slug, section, _ := strings.Cut(href, "#")
				if slug == "" {
					slug = art.Slug
				}
				target, err := reg.Article(audience, slug)
				if !assert.NoError(t, err, "%s/%s links to %q", audience, art.Slug, href) || section == "" {
					continue
				}
				var ids []string
				for _, id := range idRE.FindAllStringSubmatch(string(target.HTML), -1) {
					ids = append(ids, id[1])
				}
				assert.Contains(t, ids, section, "%s/%s links to %q", audience, art.Slug, href)
			}
		}
	}
}

// The order pages link to these sections by name.
func TestOrderPagesHelpSections(t *testing.T) {
	reg, err := help.New(docs.GuideFS)
	require.NoError(t, err)
	art, err := reg.Article("admin", "entering-orders")
	require.NoError(t, err)
	for _, id := range []string{"enter-an-order-for-a-customer", "edit-an-unpaid-order"} {
		assert.Contains(t, string(art.HTML), `id="`+id+`"`)
	}
}
