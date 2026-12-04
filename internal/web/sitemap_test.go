package web

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/docs"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/help"
)

func storefrontArticles(t *testing.T) []help.Article {
	t.Helper()
	reg, err := help.New(docs.GuideFS)
	require.NoError(t, err)
	arts := reg.TOC("storefront")
	require.NotEmpty(t, arts)
	return arts
}

func sitemapProduct(slug string, updated time.Time) domain.Product {
	return domain.Product{Slug: slug, UpdatedAt: updated}
}

var (
	sitemapURLRe     = regexp.MustCompile(`<url>(.*?)</url>`)
	sitemapLocRe     = regexp.MustCompile(`<loc>(.*?)</loc>`)
	sitemapLastModRe = regexp.MustCompile(`<lastmod>(\d{4}-\d{2}-\d{2})</lastmod>`)
)

// Every URL must carry lastmod, using the real help articles, so adding a
// help article or a static page without a date fails here.
func TestSitemapEveryPageHasLastMod(t *testing.T) {
	products := []domain.Product{sitemapProduct("chop-top", time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))}
	out := sitemapXML("https://rockabillyroasting.com", sitemapEntries(storefrontArticles(t), products))

	urls := sitemapURLRe.FindAllStringSubmatch(out, -1)
	require.NotEmpty(t, urls)
	for _, u := range urls {
		loc := sitemapLocRe.FindStringSubmatch(u[1])
		require.NotNil(t, loc)
		assert.Regexp(t, sitemapLastModRe, u[1], "%s has no lastmod: add it to pageLastMod", loc[1])
	}
	assert.NotContains(t, out, "<priority>")
	assert.NotContains(t, out, "<changefreq>")
}

// Every date in pageLastMod is a real YYYY-MM-DD date and none is in the
// future, and every entry is a page the sitemap actually lists.
func TestSitemapPageLastModEntriesAreValid(t *testing.T) {
	listed := map[string]bool{}
	for _, e := range sitemapEntries(storefrontArticles(t), nil) {
		listed[e.Path] = true
	}
	today := time.Now().UTC().Format(time.DateOnly)
	for path, date := range pageLastMod {
		_, err := time.Parse(time.DateOnly, date)
		assert.NoError(t, err, "%s: %q", path, date)
		assert.LessOrEqual(t, date, today, "%s is dated in the future", path)
		assert.True(t, listed[path], "%s has a date but is not in the sitemap", path)
	}
	_, err := time.Parse(time.DateOnly, productPageLastMod)
	assert.NoError(t, err)
}

// A product's page changes when the product does or when the shared
// product template does; the listing pages change when any product does.
func TestSitemapLastModFollowsProducts(t *testing.T) {
	old := sitemapProduct("guatemala", time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC))
	fresh := sitemapProduct("cloud-9", time.Date(2027, 3, 9, 23, 30, 0, 0, time.UTC))
	byPath := map[string]string{}
	for _, e := range sitemapEntries(nil, []domain.Product{old, fresh}) {
		byPath[e.Path] = e.LastMod
	}

	assert.Equal(t, productPageLastMod, byPath["/catalog/guatemala"], "template change is newer than the product")
	assert.Equal(t, "2027-03-09", byPath["/catalog/cloud-9"], "product edit is newer than the template")
	// Its own list, not productListingPaths: a page that shows product
	// cards but is missing from that map must fail here.
	for _, path := range []string{"/", "/catalog", "/subscriptions", "/quiz"} {
		assert.Equal(t, "2027-03-09", byPath[path], "%s shows product cards", path)
	}
	assert.Equal(t, pageLastMod["/about"], byPath["/about"], "a page with no products ignores them")
}

// The public pages search should find are all listed. Pinned here so one
// dropped from sitemapStaticPaths fails rather than vanishing quietly.
func TestSitemapListsPublicPages(t *testing.T) {
	listed := map[string]bool{}
	for _, e := range sitemapEntries(storefrontArticles(t), nil) {
		listed[e.Path] = true
	}
	for _, path := range []string{
		"/", "/catalog", "/subscriptions", "/quiz", "/wholesale", "/about",
		"/help", "/shipping", "/privacy", "/terms",
		"/help/shopping", "/help/checkout", "/help/subscriptions", "/help/account",
	} {
		assert.True(t, listed[path], "%s is missing from the sitemap", path)
	}
}

// Cart, checkout, account and code URLs never appear.
func TestSitemapExcludesPrivateAndCodeURLs(t *testing.T) {
	products := []domain.Product{sitemapProduct("chop-top", time.Now())}
	out := sitemapXML("https://rockabillyroasting.com", sitemapEntries(storefrontArticles(t), products))
	for _, m := range sitemapLocRe.FindAllStringSubmatch(out, -1) {
		path := strings.TrimPrefix(m[1], "https://rockabillyroasting.com")
		for _, bad := range []string{"/cart", "/checkout", "/account", "/admin", "/wholesale/portal"} {
			assert.False(t, path == bad || strings.HasPrefix(path, bad+"/"), "%s is in the sitemap", path)
		}
		assert.NotContains(t, path, "?", "%s carries a query", path)
	}
}

func TestSitemapEscapesLoc(t *testing.T) {
	out := sitemapXML("https://example.com/", []sitemapEntry{{Path: "/catalog/a&b", LastMod: "2026-01-01"}})
	assert.Contains(t, out, "<loc>https://example.com/catalog/a&amp;b</loc>")
}
