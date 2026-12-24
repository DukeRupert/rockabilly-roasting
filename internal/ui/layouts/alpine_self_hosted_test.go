package layouts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pinnedAlpine is the vendored build: alpinejs@3.17.6 dist/cdn.min.js, byte for
// byte as published to npm. Upgrading is a deliberate edit here, in
// docs/security/csp-audit.md, and in the file itself.
const (
	pinnedAlpineVersion = "3.17.6"
	pinnedAlpineSHA256  = "ec12bbfe1107631b4947819a300ba3a10d648ce440902b66e791f97c044c23fe"
)

var scriptSrc = regexp.MustCompile(`<script[^>]*\ssrc="([^"]+)"`)

func scriptSources(t *testing.T, html string) []string {
	t.Helper()
	var out []string
	for _, m := range scriptSrc.FindAllStringSubmatch(html, -1) {
		out = append(out, m[1])
	}
	return out
}

// The storefront once loaded alpinejs@3.x.x from a CDN: a floating version
// with no integrity hash, on every page including checkout. Both layouts now
// serve the one vendored file from our own origin.
func TestLayoutsServeAlpineFromOurOwnOrigin(t *testing.T) {
	for name, render := range map[string]func(*bytes.Buffer) error{
		"storefront": func(b *bytes.Buffer) error {
			return Storefront(StorefrontProps{Title: "Cart"}).Render(context.Background(), b)
		},
		"admin": func(b *bytes.Buffer) error { return Admin(AdminProps{Title: "Orders"}).Render(context.Background(), b) },
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			require.NoError(t, render(&buf))
			html := buf.String()

			var alpine []string
			for _, src := range scriptSources(t, html) {
				assert.False(t, strings.HasPrefix(src, "http") && !strings.Contains(src, "googletagmanager") && !strings.Contains(src, "sentry-cdn"),
					"unexpected third-party script %s", src)
				if strings.Contains(src, "alpine") {
					alpine = append(alpine, src)
				}
			}
			require.Len(t, alpine, 1, "Alpine loads exactly once")
			assert.True(t, strings.HasPrefix(alpine[0], "/static/js/alpine.min.js?v="), "same-origin and cache-busted like the CSS: %s", alpine[0])
			assert.NotContains(t, html, "jsdelivr")
			assert.Regexp(t, `<script defer src="/static/js/alpine\.min\.js\?v=`, html, "deferred, so alpine:init listeners in earlier scripts attach first")
		})
	}
}

func TestVendoredAlpineIsThePinnedRelease(t *testing.T) {
	b, err := os.ReadFile("../assets/js/alpine.min.js")
	require.NoError(t, err)
	sum := sha256.Sum256(b)
	assert.Equal(t, pinnedAlpineSHA256, hex.EncodeToString(sum[:]), "vendored Alpine changed: update the pin here and in docs/security/csp-audit.md")
	assert.Contains(t, string(b), `version:"`+pinnedAlpineVersion+`"`)
}
