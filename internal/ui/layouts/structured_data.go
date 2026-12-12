package layouts

import (
	"encoding/json"
)

// siteURL is the shop's public origin. Structured data must name absolute
// URLs, and every @id below is built on it so other blocks (the product
// page's Offers) can point at them.
const siteURL = "https://rockabillyroasting.com"

// OrganizationID and ReturnPolicyID are the @ids of the shop's Organization
// block and its one return policy. The Organization block is on every page
// (SEO step 36), so a Product Offer can refer to the policy by @id instead of
// repeating it (step 39).
const (
	OrganizationID = siteURL + "/#organization"
	ReturnPolicyID = siteURL + "/#return-policy"
)

// shopAddress is the cafe and roastery, used by both blocks.
func shopAddress() map[string]any {
	return map[string]any{
		"@type":           "PostalAddress",
		"streetAddress":   "101 W. Kennewick Ave.",
		"addressLocality": "Kennewick",
		"addressRegion":   "WA",
		"postalCode":      "99336",
		"addressCountry":  "US",
	}
}

// organizationLD is the one Organization block, the same on every page. It
// carries the shop's return policy, which reads as it always has. It states
// no shipping policy: the two shipping rates the old block gave for the whole
// US ($0 and $6, no condition attached) were wrong for most orders, and SEO
// step 22 removes them. The real rule ($6 flat, free at $50) goes back on
// here after the ads gate (step 37).
func organizationLD() map[string]any {
	return map[string]any{
		"@context":     "https://schema.org",
		"@type":        "Organization",
		"@id":          OrganizationID,
		"name":         brandName,
		"url":          siteURL,
		"logo":         siteURL + "/static/rockabilly-logo.png",
		"email":        "info@rockabillyroasting.com",
		"telephone":    "+1-509-492-0668",
		"foundingDate": "2014",
		"address":      shopAddress(),
		"sameAs": []string{
			"https://www.facebook.com/rockabillyroasting/",
			"https://www.instagram.com/rockabillyroasting/",
		},
		"hasMerchantReturnPolicy": map[string]any{
			"@type":                "MerchantReturnPolicy",
			"@id":                  ReturnPolicyID,
			"applicableCountry":    "US",
			"returnPolicyCategory": "https://schema.org/MerchantReturnNotPermitted",
		},
	}
}

// cafeLD describes the cafe itself: where it is and when it's open. It goes
// on the home and About pages only (SEO step 38); on a product page it told
// search engines the page was about a coffee shop. Opening hours must match
// the footer and the Google listing (step 24).
func cafeLD() map[string]any {
	return map[string]any{
		"@context":           "https://schema.org",
		"@type":              "CafeOrCoffeeShop",
		"@id":                siteURL + "/#cafe",
		"name":               brandName,
		"url":                siteURL,
		"image":              siteURL + "/static/rockabilly-logo.png",
		"telephone":          "+1-509-492-0668",
		"priceRange":         "$",
		"servesCuisine":      "Coffee",
		"address":            shopAddress(),
		"geo":                map[string]any{"@type": "GeoCoordinates", "latitude": 46.2112, "longitude": -119.1372},
		"parentOrganization": map[string]any{"@id": OrganizationID},
		"openingHoursSpecification": []map[string]any{
			{"@type": "OpeningHoursSpecification", "dayOfWeek": []string{"Monday", "Tuesday", "Wednesday", "Thursday"}, "opens": "07:00", "closes": "14:00"},
			{"@type": "OpeningHoursSpecification", "dayOfWeek": []string{"Friday", "Saturday"}, "opens": "08:00", "closes": "16:00"},
		},
	}
}

// structuredDataScripts renders the layout's JSON-LD: the Organization block,
// and the cafe block when the page asks for it.
func structuredDataScripts(props StorefrontProps) string {
	out := ldScript(organizationLD())
	if props.LocalBusiness {
		out += ldScript(cafeLD())
	}
	return out
}

// ldScript wraps one block in its script tag. json.Marshal escapes <, > and
// &, so nothing in a block can close the tag early.
func ldScript(block map[string]any) string {
	b, err := json.Marshal(block)
	if err != nil {
		return ""
	}
	return `<script type="application/ld+json">` + string(b) + `</script>`
}
