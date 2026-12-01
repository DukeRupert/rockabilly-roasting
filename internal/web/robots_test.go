package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// robotsDirectives returns every "Key: value" line of one group, in order.
func robotsDirectives(body, ua string) []string {
	var out []string
	var cur string
	for _, line := range strings.Split(body, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), "user-agent") {
			cur = strings.TrimSpace(v)
			continue
		}
		if cur == ua && !strings.EqualFold(strings.TrimSpace(k), "sitemap") {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

// robotsGroups splits a robots.txt body into its groups, keyed by user agent.
func robotsGroups(body string) map[string][]string {
	groups := map[string][]string{}
	var ua string
	for _, line := range strings.Split(body, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "user-agent":
			ua = v
		case "disallow":
			groups[ua] = append(groups[ua], v)
		}
	}
	return groups
}

// wantRobotsDisallow is every path each group must carry, spelled out.
var wantRobotsDisallow = []string{
	"/admin/",
	"/account/",
	"/cart",
	"/checkout",
	"/api/",
	"/auth/",
	"/webhooks/",
	"/wholesale/portal",
	"/wholesale/checkout",
	"/catalog?",
}

// A crawler follows only its own group, so the AI crawler groups must repeat
// the full list. They used to carry only /catalog?, which let GPTBot and
// meta-externalagent into the cart, checkout, account and API paths.
func TestRobotsTxtNamedGroupsCarryFullDisallowList(t *testing.T) {
	groups := robotsGroups(robotsTxt("https://example.test"))

	for _, ua := range []string{"*", "GPTBot", "meta-externalagent"} {
		got, ok := groups[ua]
		require.True(t, ok, "group %q missing", ua)
		// A literal list, not robotsDisallow: shrinking the shared list
		// must fail here rather than pass by comparing it with itself.
		assert.Equal(t, wantRobotsDisallow, got, "group %q", ua)
	}
}

// No search crawler gets a group of its own, and no group blocks the site.
func TestRobotsTxtBlocksNoSearchCrawler(t *testing.T) {
	body := robotsTxt("https://example.test")
	groups := robotsGroups(body)

	assert.Len(t, groups, 3, "only *, GPTBot and meta-externalagent")
	for ua, paths := range groups {
		assert.NotContains(t, paths, "/", "group %q blocks the whole site", ua)
	}
	assert.Contains(t, body, "Sitemap: https://example.test/sitemap.xml\n")
}

// The AI crawler groups exist to slow those crawlers down, and the * group
// allows the rest of the site.
func TestRobotsTxtCrawlDelayAndAllow(t *testing.T) {
	body := robotsTxt("https://example.test")

	assert.Contains(t, robotsDirectives(body, "*"), "Allow: /")
	assert.NotContains(t, robotsDirectives(body, "*"), "Crawl-delay: 30", "search crawlers are not slowed")
	for _, ua := range []string{"GPTBot", "meta-externalagent"} {
		assert.Contains(t, robotsDirectives(body, ua), "Crawl-delay: 30", "group %q", ua)
	}
}

// The handler serves exactly what robotsTxt builds, as plain text.
func TestRobotsTxtHandlerServesBuiltFile(t *testing.T) {
	d := newTestDeps()
	d.BaseURL = "https://example.test"

	rec := httptest.NewRecorder()
	d.handleRobotsTxt(rec, httptest.NewRequest(http.MethodGet, "/robots.txt", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, robotsTxt("https://example.test"), rec.Body.String())
	for _, ua := range []string{"GPTBot", "meta-externalagent"} {
		assert.Equal(t, wantRobotsDisallow, robotsGroups(rec.Body.String())[ua], "group %q", ua)
	}
}
