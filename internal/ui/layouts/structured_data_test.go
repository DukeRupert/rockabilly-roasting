package layouts

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ldBlock = regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`)

// renderLD renders a storefront page and returns its JSON-LD blocks, parsed.
func renderLD(t *testing.T, props StorefrontProps) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, Storefront(props).Render(templ.WithChildren(context.Background(), templ.NopComponent), &buf))
	var blocks []map[string]any
	for _, m := range ldBlock.FindAllStringSubmatch(buf.String(), -1) {
		var b map[string]any
		require.NoError(t, json.Unmarshal([]byte(m[1]), &b), "JSON-LD block is not valid JSON: %s", m[1])
		blocks = append(blocks, b)
	}
	return blocks
}

func blocksOfType(blocks []map[string]any, typ string) []map[string]any {
	var out []map[string]any
	for _, b := range blocks {
		if b["@type"] == typ {
			out = append(out, b)
		}
	}
	return out
}

// SEO step 36: one Organization block with the same @id on every page.
// Step 38: the cafe block only where the page asks for it (home and About).
func TestStructuredData_OrganizationEverywhereCafeOnlyWhereAsked(t *testing.T) {
	plain := renderLD(t, StorefrontProps{Title: "Chop Top"})
	orgs := blocksOfType(plain, "Organization")
	require.Len(t, orgs, 1)
	assert.Equal(t, OrganizationID, orgs[0]["@id"])
	assert.Equal(t, "2014", orgs[0]["foundingDate"])
	policy, _ := orgs[0]["hasMerchantReturnPolicy"].(map[string]any)
	assert.Equal(t, ReturnPolicyID, policy["@id"])
	assert.Empty(t, blocksOfType(plain, "CafeOrCoffeeShop"), "a page that is not home or About carries the cafe block")

	local := renderLD(t, StorefrontProps{Title: "Home", LocalBusiness: true})
	require.Len(t, blocksOfType(local, "Organization"), 1)
	cafes := blocksOfType(local, "CafeOrCoffeeShop")
	require.Len(t, cafes, 1)
	parent, _ := cafes[0]["parentOrganization"].(map[string]any)
	assert.Equal(t, OrganizationID, parent["@id"])
	assert.NotEmpty(t, cafes[0]["openingHoursSpecification"])
}

// SEO step 22: no shipping rate stated for the whole US with no condition.
// The real rule goes on the Organization after the ads gate (step 37).
func TestStructuredData_NoUnconditionalShippingRates(t *testing.T) {
	for _, local := range []bool{false, true} {
		for _, b := range renderLD(t, StorefrontProps{LocalBusiness: local}) {
			raw, err := json.Marshal(b)
			require.NoError(t, err)
			assert.False(t, strings.Contains(string(raw), "shippingRate") || strings.Contains(string(raw), "shippingDetails"),
				"%v block states a shipping rate: %s", b["@type"], raw)
		}
	}
}
