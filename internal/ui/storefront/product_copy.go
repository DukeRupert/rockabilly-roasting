package storefront

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dukerupert/hiri/internal/domain"
)

// The product page's per-coffee words come from the ads-launch spec. They live
// here, keyed by slug, rather than in admin: there is no field for a roast
// line, a two-line "tastes like" or a single question, and the spec writes
// them per coffee. A coffee the spec doesn't name (a new or seasonal one)
// simply goes without them. The long description stays in admin.

type productCopy struct {
	// RoastLine is the H1's second line: "Dark roast coffee".
	RoastLine string
	// TastesLike is the two-line summary under the name.
	TastesLike string
	// Q and A are the page's one question. Empty while the answer waits on
	// a claim nobody has approved.
	Q, A string
}

var productCopyBySlug = map[string]productCopy{
	"chop-top": {
		RoastLine:  "Dark roast coffee",
		TastesLike: "Dark chocolate and raisin. Big body, no bite.",
		Q:          "Is Chop Top bitter?",
		A:          "No. It's our darkest roast, but it's low in acidity with a little sweetness and a clean finish.",
	},
	"2-stroke": {
		RoastLine:  "Medium-dark roast coffee",
		TastesLike: "Toasted nuts and chocolate. Buttery finish.",
		Q:          "Is 2-Stroke good for espresso?",
		A:          `Yes. It's full bodied and low in acidity, and it pulls a smooth, chocolatey shot. Pick "Ground for espresso" if you don't grind at home.`,
	},
	"bike-blend": {
		RoastLine:  "Medium roast coffee",
		TastesLike: "Milk chocolate with a little berry and apple. Very smooth.",
		Q:          "What does Bike Blend taste like?",
		A:          "Milk chocolate, berry and apple. It's a medium roast with medium body and a very smooth finish.",
	},
	"cloud-9": {
		RoastLine:  "Medium roast coffee",
		TastesLike: "Dark chocolate and brown sugar, with berry and sweet orange up top.",
		Q:          "Why roast each coffee separately?",
		A:          "Each origin tastes best at its own roast. Roasting them one at a time, then blending, lets each one do its part.",
	},
	"guatemala": {
		RoastLine:  "Medium-dark roast, single origin",
		TastesLike: "Milk chocolate and caramel, with a little red apple. Malty finish.",
		Q:          "Is this a blend?",
		A:          "No. It's a single origin coffee, all from Guatemala.",
	},
	"ethiopia": {
		RoastLine:  "Light roast, single origin",
		TastesLike: "Lemon, berry, a little floral. Light and clean.",
		Q:          "Is light roast weaker?",
		A:          "No. It's lighter in body and brighter in flavor, not weaker. This one has high acidity, which is the lively, citrus kind of taste.",
	},
	// The owner asked for "white coffee" on 2026-12-29: customers were buying
	// this one without knowing what it is.
	"rev-it-up": {
		RoastLine:  "White coffee, for espresso only",
		TastesLike: "Almond, peanut and peanut butter. Light, nutty and nothing like regular coffee.",
		Q:          "What is white coffee?",
		A:          "Coffee roasted far lighter than a light roast. There's no milk in it. It tastes nutty and low in acid, with a finish more like tea, and it's made to be pulled as espresso.",
	},
	// The spec's answer ends on "[WAITING: decaf process]"; the client has
	// since confirmed Swiss Water. Organic and fair trade stay out until the
	// certificates are confirmed.
	"cascadia": {
		RoastLine:  "Decaf, medium roast",
		TastesLike: "Clean, sweet and balanced. Tastes like coffee, not like decaf.",
		Q:          "Is Cascadia decaf?",
		A:          "Yes. Cascadia is our decaf coffee. The caffeine is taken out without chemicals, by the Swiss Water Process.",
	},
}

func copyFor(slug string) productCopy { return productCopyBySlug[slug] }

// lighterDarkerOrder is the spec's fixed scale for "Lighter or darker?",
// lightest first. Rev It Up is not on it, so its page shows no pair.
var lighterDarkerOrder = []string{"ethiopia", "bike-blend", "cloud-9", "cascadia", "2-stroke", "guatemala", "chop-top"}

// LighterDarkerSlugs returns the coffees either side of slug on the fixed
// scale: "" at either end. onScale is false for a coffee the scale doesn't
// name, whose page falls back to the older roast-level neighbours.
func LighterDarkerSlugs(slug string) (lighter, darker string, onScale bool) {
	for i, s := range lighterDarkerOrder {
		if s != slug {
			continue
		}
		if i > 0 {
			lighter = lighterDarkerOrder[i-1]
		}
		if i < len(lighterDarkerOrder)-1 {
			darker = lighterDarkerOrder[i+1]
		}
		return lighter, darker, true
	}
	return "", "", false
}

// OffTheScale lists coffees the spec keeps off "Lighter or darker?" entirely.
func OffTheScale(slug string) bool { return slug == "rev-it-up" }

// --- Options: the stored values are lowercase and in no useful order ------

func isGrindOption(o domain.ProductOption) bool {
	return strings.Contains(strings.ToLower(o.Name), "grind")
}

func isSizeOption(o domain.ProductOption) bool {
	n := strings.ToLower(o.Name)
	return strings.Contains(n, "size") || strings.Contains(n, "weight")
}

// optionHeading is the spec's label over each chip row.
func optionHeading(o domain.ProductOption) string {
	switch {
	case isGrindOption(o):
		return "Grind"
	case isSizeOption(o):
		return "Size"
	}
	return o.Name
}

var grindOrder = []string{"whole bean", "drip", "french press", "espresso"}

var grindLabels = map[string]string{
	"whole bean":   "Whole bean (I have a grinder)",
	"drip":         "Ground for drip",
	"french press": "Ground for French press",
	"espresso":     "Ground for espresso",
}

var sizeValuePattern = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\s*(oz|lb|lbs)\s*$`)

// sizeOunces reads "12oz" or "5 lb" as ounces; 0 when it isn't a weight.
func sizeOunces(v string) float64 {
	m := sizeValuePattern.FindStringSubmatch(strings.ToLower(v))
	if m == nil {
		return 0
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	if m[2] == "oz" {
		return n
	}
	return n * 16
}

// optionChipLabel is what a chip says: the spec's grind words, and sizes as
// "12oz" / "3 lb".
func optionChipLabel(o domain.ProductOption, v domain.ProductOptionValue) string {
	raw := strings.ToLower(strings.TrimSpace(v.Value))
	if isGrindOption(o) {
		if l, ok := grindLabels[raw]; ok {
			return l
		}
		return v.Value
	}
	if isSizeOption(o) {
		if m := sizeValuePattern.FindStringSubmatch(raw); m != nil {
			if m[2] == "oz" {
				return m[1] + "oz"
			}
			return m[1] + " lb"
		}
	}
	return v.Value
}

// orderedValues sorts a group's chips: sizes small to large, grinds in the
// spec's order, anything else as stored.
func orderedValues(o domain.ProductOption, values []domain.ProductOptionValue) []domain.ProductOptionValue {
	out := append([]domain.ProductOptionValue(nil), values...)
	switch {
	case isSizeOption(o):
		sort.SliceStable(out, func(i, j int) bool { return sizeOunces(out[i].Value) < sizeOunces(out[j].Value) })
	case isGrindOption(o):
		rank := func(v string) int {
			for i, g := range grindOrder {
				if strings.ToLower(strings.TrimSpace(v)) == g {
					return i
				}
			}
			return len(grindOrder)
		}
		sort.SliceStable(out, func(i, j int) bool { return rank(out[i].Value) < rank(out[j].Value) })
	}
	return out
}

// buyBoxValues is what a chip row offers. An espresso-only coffee shows one
// grind, "Ground for espresso", already picked: its "Pick a grind" step does
// not apply.
func buyBoxValues(o domain.ProductOption, values []domain.ProductOptionValue, espressoOnly bool) []domain.ProductOptionValue {
	vals := orderedValues(o, values)
	if !espressoOnly || !isGrindOption(o) {
		return vals
	}
	for _, v := range vals {
		if strings.EqualFold(strings.TrimSpace(v.Value), "espresso") {
			return []domain.ProductOptionValue{v}
		}
	}
	return vals
}

// preselected is the chip that starts picked in a row, or "" for none. The
// grind row never starts picked (the spec: "Never preselect a grind"),
// except the espresso-only one-chip row. Other rows start on the default
// variant's value, else the smallest size, else the first chip.
func preselected(o domain.ProductOption, shown []domain.ProductOptionValue, defaultIDs map[string]bool) string {
	if len(shown) == 0 {
		return ""
	}
	if isGrindOption(o) {
		if len(shown) == 1 {
			return shown[0].ID.String()
		}
		return ""
	}
	for _, v := range shown {
		if defaultIDs[v.ID.String()] {
			return v.ID.String()
		}
	}
	return shown[0].ID.String()
}
