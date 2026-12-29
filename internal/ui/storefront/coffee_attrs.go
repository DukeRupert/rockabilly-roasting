package storefront

import "strings"

// CoffeeAttrs holds coffee-specific product attributes for template rendering.
// This is a presentation type populated by the handler from whatever attribute
// storage the domain layer provides. Nil means "no coffee attributes."
type CoffeeAttrs struct {
	RoastLevel     string   // "light", "medium-light", "medium", "medium-dark", "dark"
	Process        string   // "washed", "natural", "honey"
	OriginType     string   // "single-origin", "blend"
	Regions        []string // e.g. ["Ethiopia", "Guatemala"]
	TastingNotes   []string // max 4-5, e.g. ["berry", "dark chocolate"]
	Body           string   // "light", "medium", "full"
	Acidity        string   // "low", "medium", "high"
	Sweetness      string   // "low", "medium", "high"
	Finish         string   // e.g. "clean and crisp"
	BrewMethods    []string // e.g. ["espresso", "pour-over"]
	IsDecaf        bool
	IsWhiteCoffee  bool // roasted far lighter than a light roast (Rev It Up); nothing to do with milk
	IsEspressoOnly bool // brewed as espresso and nothing else (Rev It Up)
	IsSeasonal     bool
	Certifications []string // e.g. ["organic", "fair-trade"]
}

// roastLevelIndex returns 1-5 for the roast level (light=1, dark=5).
// Returns 0 for unrecognized values — callers should use validRoastLevel() to guard.
func roastLevelIndex(level string) int {
	switch strings.ToLower(level) {
	case "light":
		return 1
	case "medium-light":
		return 2
	case "medium":
		return 3
	case "medium-dark":
		return 4
	case "dark":
		return 5
	default:
		return 0
	}
}

// validRoastLevel returns true if the roast level is a recognized enum value.
func validRoastLevel(level string) bool {
	return roastLevelIndex(level) > 0
}

// roastLevelLabel returns a display label for the roast level.
func roastLevelLabel(level string) string {
	switch strings.ToLower(level) {
	case "light":
		return "Light"
	case "medium-light":
		return "Medium-Light"
	case "medium":
		return "Medium"
	case "medium-dark":
		return "Medium-Dark"
	case "dark":
		return "Dark"
	default:
		return ""
	}
}

// originLine returns a formatted origin string like "Single Origin — Ethiopia"
// or "Blend — Ethiopia, Guatemala".
func originLine(attrs *CoffeeAttrs) string {
	if attrs == nil {
		return ""
	}
	var prefix string
	switch strings.ToLower(attrs.OriginType) {
	case "single-origin":
		prefix = "Single Origin"
	case "blend":
		prefix = "Blend"
	default:
		prefix = ""
	}
	regions := strings.Join(attrs.Regions, ", ")
	if prefix != "" && regions != "" {
		return prefix + " — " + regions
	}
	if prefix != "" {
		return prefix
	}
	return regions
}

// scaleLevel returns 1-3 for low/medium/high (or full) enum values.
func scaleLevel(val string) int {
	switch strings.ToLower(val) {
	case "low", "light":
		return 1
	case "medium":
		return 2
	case "high", "full":
		return 3
	default:
		return 0
	}
}

// formatFilterValue returns a human-readable label for an attribute filter value slug.
// Handles hyphenated slugs and special cases.
func formatFilterValue(value string) string {
	switch strings.ToLower(value) {
	case "single-origin":
		return "Single Origin"
	case "medium-light":
		return "Medium Light"
	case "medium-dark":
		return "Medium Dark"
	case "pour-over":
		return "Pour-Over"
	case "french-press":
		return "French Press"
	case "cold-brew":
		return "Cold Brew"
	case "fair-trade":
		return "Fair Trade"
	case "rainforest-alliance":
		return "Rainforest Alliance"
	case "true":
		return "Yes"
	case "false":
		return "No"
	default:
		return strings.Title(strings.ReplaceAll(value, "-", " ")) //nolint:staticcheck
	}
}

// formatBrewMethod returns a display label for a brew method slug.
func formatBrewMethod(method string) string {
	switch strings.ToLower(method) {
	case "espresso":
		return "Espresso"
	case "drip":
		return "Drip"
	case "pour-over":
		return "Pour-Over"
	case "french-press":
		return "French Press"
	case "cold-brew":
		return "Cold Brew"
	default:
		return strings.Title(method) //nolint:staticcheck
	}
}

// formatCertification returns a display label for a certification slug.
func formatCertification(cert string) string {
	switch strings.ToLower(cert) {
	case "organic":
		return "Organic"
	case "fair-trade":
		return "Fair Trade"
	case "rainforest-alliance":
		return "Rainforest Alliance"
	default:
		return strings.Title(strings.ReplaceAll(cert, "-", " ")) //nolint:staticcheck
	}
}

// hasTastingProfile returns true if the attributes have enough data to render
// the tasting profile section.
func hasTastingProfile(attrs *CoffeeAttrs) bool {
	if attrs == nil {
		return false
	}
	return hasFlavorScales(attrs) || hasProfileDetails(attrs)
}

// hasFlavorScales returns true if at least one flavor scale (body/acidity/sweetness) is set.
func hasFlavorScales(attrs *CoffeeAttrs) bool {
	return attrs.Body != "" || attrs.Acidity != "" || attrs.Sweetness != ""
}

// hasProfileDetails returns true if process, finish, brew methods, certs, or seasonal are set.
func hasProfileDetails(attrs *CoffeeAttrs) bool {
	return attrs.Process != "" || attrs.Finish != "" || len(attrs.BrewMethods) > 0 ||
		len(attrs.Certifications) > 0 || attrs.IsSeasonal
}

// cardTastingNotes returns at most n tasting notes joined by ", " with title case.
func cardTastingNotes(notes []string, n int) string {
	if len(notes) == 0 {
		return ""
	}
	if n > len(notes) {
		n = len(notes)
	}
	titled := make([]string, n)
	for i := 0; i < n; i++ {
		titled[i] = strings.Title(notes[i]) //nolint:staticcheck
	}
	return strings.Join(titled, ", ")
}

// cardTastingNotesList returns at most n tasting notes with title case as a slice.
func cardTastingNotesList(notes []string, n int) []string {
	if len(notes) == 0 {
		return nil
	}
	if n > len(notes) {
		n = len(notes)
	}
	titled := make([]string, n)
	for i := 0; i < n; i++ {
		titled[i] = strings.Title(notes[i]) //nolint:staticcheck
	}
	return titled
}

// roastEndLabel returns CSS classes for the LIGHT/DARK labels on roast dot scales.
// chrome-deep reads on both paper and ink surfaces.
func roastEndLabel(size string) string {
	if size == "large" {
		return "font-oswald font-bold text-[0.6rem] text-chrome-deep leading-none"
	}
	return "font-oswald font-bold text-[0.55rem] text-chrome-deep leading-none"
}

// cardAltText returns enriched alt text for product card images.
// e.g. "Chop Top — Dark Roast, Berry & Dark Chocolate"
func cardAltText(title string, attrs *CoffeeAttrs) string {
	if attrs == nil {
		return title
	}
	var parts []string
	if validRoastLevel(attrs.RoastLevel) {
		parts = append(parts, roastLevelLabel(attrs.RoastLevel)+" Roast")
	}
	if len(attrs.TastingNotes) > 0 {
		parts = append(parts, cardTastingNotes(attrs.TastingNotes, 3))
	}
	if len(parts) == 0 {
		return title
	}
	return title + " — " + strings.Join(parts, ", ")
}

// placeholderTint returns a CSS class for tinting the image placeholder
// background based on roast level, so missing-image cards still look distinct.
func placeholderTint(attrs *CoffeeAttrs) string {
	if attrs == nil || !validRoastLevel(attrs.RoastLevel) {
		return ""
	}
	switch roastLevelIndex(attrs.RoastLevel) {
	case 1:
		return "bg-rr-amber/5"
	case 2:
		return "bg-rr-amber/10"
	case 3:
		return "bg-rr-amber/15"
	case 4:
		return "bg-rr-red/10"
	case 5:
		return "bg-rr-red/15"
	default:
		return ""
	}
}

// CoffeeTags returns the stamps a coffee carries on every surface it appears:
// DECAF, WHITE COFFEE and ESPRESSO ONLY, what it is before how to brew it. The marketing spec makes these non-negotiable: one
// surface showing Cascadia without DECAF is a launch fail, so every card,
// line and page renders them through coffeeTagStamps, and the dropdowns and
// Svelte pages, which can't, spell them out as text.
func CoffeeTags(c *CoffeeAttrs) []string {
	if c == nil {
		return nil
	}
	var tags []string
	if c.IsDecaf {
		tags = append(tags, "Decaf")
	}
	if c.IsWhiteCoffee {
		tags = append(tags, "White coffee")
	}
	if c.IsEspressoOnly {
		tags = append(tags, "Espresso only")
	}
	return tags
}

// TitleWithTags is a coffee's name with its stamps in words, "Rev It Up
// (White coffee, Espresso only)", for a dropdown option, which can't hold one.
func TitleWithTags(title string, tags []string) string {
	if len(tags) == 0 {
		return title
	}
	return title + " (" + strings.Join(tags, ", ") + ")"
}
