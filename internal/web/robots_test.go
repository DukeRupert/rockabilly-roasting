package web

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

// A crawler follows only its own group, so the AI crawler groups must repeat
// the full list. They used to carry only /catalog?, which let GPTBot and
// meta-externalagent into the cart, checkout, account and API paths.
func TestRobotsTxtNamedGroupsCarryFullDisallowList(t *testing.T) {
	groups := robotsGroups(robotsTxt("https://example.test"))

	for _, ua := range []string{"*", "GPTBot", "meta-externalagent"} {
		got, ok := groups[ua]
		require.True(t, ok, "group %q missing", ua)
		assert.Equal(t, robotsDisallow, got, "group %q", ua)
		for _, p := range []string{"/cart", "/checkout", "/account/", "/api/"} {
			assert.Contains(t, got, p, "group %q", ua)
		}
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
