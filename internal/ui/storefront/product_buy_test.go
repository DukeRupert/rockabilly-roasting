package storefront

import (
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// The product page's buy box against the ads-launch spec. The fixture is
// shaped like production: options named "weight" and "grind" in lowercase,
// stored in no useful order, a variant for every size and grind.

type coffeeFixture struct {
	props   ProductDetailProps
	sizeIDs map[string]string // "12oz" -> option value id
	grindID map[string]string // "espresso" -> option value id
	variant map[string]string // "12oz/espresso" -> variant id
	plans   map[domain.SubscriptionInterval]domain.SubscriptionPlan
}

func newCoffeeFixture(slug, title string, sizes []string, prices map[string]int) coffeeFixture {
	productID, weightID, grindOptID := uuid.New(), uuid.New(), uuid.New()
	f := coffeeFixture{sizeIDs: map[string]string{}, grindID: map[string]string{}, variant: map[string]string{}, plans: map[domain.SubscriptionInterval]domain.SubscriptionPlan{}}
	var sizeVals, grindVals []domain.ProductOptionValue
	for _, s := range sizes {
		id := uuid.New()
		f.sizeIDs[s] = id.String()
		sizeVals = append(sizeVals, domain.ProductOptionValue{ID: id, ProductOptionID: weightID, Value: s})
	}
	for _, g := range []string{"drip", "french press", "espresso", "whole bean"} {
		id := uuid.New()
		f.grindID[g] = id.String()
		grindVals = append(grindVals, domain.ProductOptionValue{ID: id, ProductOptionID: grindOptID, Value: g})
	}
	vmap := map[string]VariantOptionEntry{}
	var variants []VariantWithPrice
	// The default is the cheapest size, wherever it is stored.
	defSize := sizes[0]
	for _, s := range sizes {
		if prices[s] < prices[defSize] {
			defSize = s
		}
	}
	for _, s := range sizes {
		for g, gid := range f.grindID {
			id := uuid.New()
			price := prices[s]
			variants = append(variants, VariantWithPrice{Variant: domain.Variant{ID: id, IsDefault: s == defSize && g == "drip"}, BasePrice: &price})
			vmap[id.String()] = VariantOptionEntry{OptionValueIDs: []string{f.sizeIDs[s], gid}, Price: &price}
			f.variant[s+"/"+g] = id.String()
		}
	}
	var plans []domain.SubscriptionPlan
	// Not in cadence order, and every 2 weeks not first, so "start on every
	// 2 weeks" can't pass by taking the first plan.
	for _, iv := range []domain.SubscriptionInterval{domain.SubscriptionIntervalEvery30Days, domain.SubscriptionIntervalEvery14Days, domain.SubscriptionIntervalEvery7Days} {
		p := domain.SubscriptionPlan{ID: uuid.New(), Interval: iv, IntervalCount: 1, DiscountPct: 10}
		f.plans[iv] = p
		plans = append(plans, p)
	}
	def := prices[defSize]
	f.props = ProductDetailProps{
		Product:  &domain.Product{ID: productID, Title: title, Slug: slug, Subscribable: true},
		Variants: variants,
		Options: []OptionWithValues{
			{Option: domain.ProductOption{ID: grindOptID, ProductID: productID, Name: "grind"}, Values: grindVals},
			{Option: domain.ProductOption{ID: weightID, ProductID: productID, Name: "weight"}, Values: sizeVals},
		},
		VariantMap:        vmap,
		DefaultPrice:      &def,
		SubscriptionPlans: plans,
		Coffee:            &CoffeeAttrs{RoastLevel: "dark"},
	}
	return f
}

// chopTop's sizes are stored 3lb, 12oz, 5lb, as in production.
func chopTop() coffeeFixture {
	return newCoffeeFixture("chop-top", "Chop Top", []string{"3lb", "12oz", "5lb"}, map[string]int{"12oz": 1800, "3lb": 6480, "5lb": 9600})
}

func chipLabels(html, rowHeading string) []string {
	row := regexp.MustCompile(`(?s)data-heading="` + rowHeading + `">(.*?)</div>`).FindStringSubmatch(html)
	if row == nil {
		return nil
	}
	var out []string
	for _, m := range regexp.MustCompile(`(?s)<button[^>]*class="buy-chip[^>]*>\s*(.*?)\s*</button>`).FindAllStringSubmatch(row[1], -1) {
		out = append(out, m[1])
	}
	return out
}

func pressed(html, label string) bool {
	m := regexp.MustCompile(`aria-pressed="(true|false)"[^>]*>\s*` + regexp.QuoteMeta(label) + `\s*<`).FindStringSubmatch(html)
	return m != nil && m[1] == "true"
}

func buyButtons(html string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`(?s)<button[^>]*data-buy-action[^>]*>\s*(.*?)\s*</button>`).FindAllStringSubmatch(html, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestBuyBoxChipsInTheSpecsOrderAndWords(t *testing.T) {
	page := renderProduct(t, chopTop().props)

	assert.Equal(t, []string{"12oz", "3 lb", "5 lb"}, chipLabels(page, "Size"), "small to large, whatever the stored order")
	assert.Equal(t, []string{"Whole bean (I have a grinder)", "Ground for drip", "Ground for French press", "Ground for espresso"}, chipLabels(page, "Grind"))
	assert.Less(t, strings.Index(page, `data-heading="Size"`), strings.Index(page, `data-heading="Grind"`), "size row first")

	assert.True(t, pressed(page, "12oz"), "the default size starts picked")
	for _, g := range chipLabels(page, "Grind") {
		assert.False(t, pressed(page, g), "never preselect a grind: %s", g)
	}
}

func TestBuyButtonWaitsForAGrind(t *testing.T) {
	page := renderProduct(t, chopTop().props)
	btns := buyButtons(page)
	require.Len(t, btns, 2, "the in-page button and the phone bar")
	for _, b := range btns {
		assert.Equal(t, "Pick a grind", b)
	}
	assert.Regexp(t, regexp.MustCompile(`<button[^>]*id="buy-action"[^>]*disabled`), page)
	assert.Regexp(t, regexp.MustCompile(`<button[^>]*id="mobile-buy-action"[^>]*disabled`), page)
	assert.Contains(t, page, `id="selected-variant-id" value="">`, "no variant chosen yet")

	// On a phone the bar is the only button.
	assert.Regexp(t, regexp.MustCompile(`id="buy-action"[^>]*class="hidden sm:flex`), page)
	assert.Regexp(t, regexp.MustCompile(`id="mobile-buy-bar"\s+class="sm:hidden fixed`), page)
	// No quantity stepper on the product page.
	assert.NotContains(t, page, `type="number"`)
	// No floating back-to-top here.
	assert.Contains(t, page, "<div data-hide-back-to-top hidden></div>")
}

func TestEspressoOnlyShowsOneGrindAlreadyPicked(t *testing.T) {
	f := newCoffeeFixture("rev-it-up", "Rev It Up", []string{"1lb", "3lb", "5lb"}, map[string]int{"1lb": 1800, "3lb": 6480, "5lb": 9600})
	f.props.Coffee = &CoffeeAttrs{IsEspressoOnly: true, RoastLevel: "blonde"}
	page := renderProduct(t, f.props)

	assert.Equal(t, []string{"Ground for espresso"}, chipLabels(page, "Grind"))
	assert.True(t, pressed(page, "Ground for espresso"))
	assert.Equal(t, []string{"1 lb", "3 lb", "5 lb"}, chipLabels(page, "Size"))
	for _, b := range buyButtons(page) {
		assert.Equal(t, "Add to cart · $18.00", b)
	}
	assert.Contains(t, page, `value="`+f.variant["1lb/espresso"]+`"`, "the form carries the espresso variant")
}

func TestChipsNoVariantUsesAreLeftOut(t *testing.T) {
	f := chopTop()
	// Drop every 5 lb variant: the 5 lb chip has nothing to sell.
	for k, vid := range f.variant {
		if strings.HasPrefix(k, "5lb/") {
			delete(f.props.VariantMap, vid)
		}
	}
	assert.Equal(t, []string{"12oz", "3 lb"}, chipLabels(renderProduct(t, f.props), "Size"))
}

func TestOneBagIsTheDefaultMode(t *testing.T) {
	page := renderProduct(t, chopTop().props)
	assert.Regexp(t, regexp.MustCompile(`value="onetime"[^>]*checked`), page)
	assert.Contains(t, page, `<div id="buy-cadence" class="mb-6 hidden">`, "cadence only in Daily Grind mode")
	assert.Contains(t, page, "$16.20 a bag. Save 10%. Cancel anytime.")
	assert.Equal(t, 1, strings.Count(page, "Save 10%"), `say "Save 10%" once`)
}

func TestDailyGrindPreselected(t *testing.T) {
	f := chopTop()
	f.props.StartInDailyGrind = true
	// Pick a grind server-side by making whole bean the only grind, so the
	// label has a price to show.
	page := renderProduct(t, f.props)
	assert.Regexp(t, regexp.MustCompile(`value="grind"[^>]*checked`), page)
	assert.Contains(t, page, `<div id="buy-cadence" class="mb-6">`)

	// The price tag shows the member price beside the struck one-bag price.
	assert.Regexp(t, regexp.MustCompile(`(?s)id="price-display".*?line-through">\$18\.00</span>\s*<span[^>]*>\$16\.20</span>`), page)
}

func TestCadenceStartsOnTheMembersFavourite(t *testing.T) {
	f := chopTop()
	f.props.StartInDailyGrind = true

	// No favourite known: every 2 weeks.
	page := renderProduct(t, f.props)
	assert.Regexp(t, regexp.MustCompile(`value="`+f.plans[domain.SubscriptionIntervalEvery14Days].ID.String()+`"[^>]*selected`), page)
	assert.NotContains(t, page, "Most members pick")

	// The favourite, without a majority: selected, but no claim.
	f.props.DefaultPlanID = f.plans[domain.SubscriptionIntervalEvery30Days].ID.String()
	page = renderProduct(t, f.props)
	assert.Regexp(t, regexp.MustCompile(`value="`+f.props.DefaultPlanID+`"[^>]*selected`), page)
	assert.NotContains(t, page, "Most members pick")

	// With a majority, the line.
	f.props.MostMembersPick = true
	page = renderProduct(t, f.props)
	assert.Contains(t, page, "Most members pick every month.")
}

func TestFirstBagPriceWithACode(t *testing.T) {
	f := chopTop()
	f.props.StartInDailyGrind = true
	f.props.Offer = welcomeOffer()
	f.props.Coffee = &CoffeeAttrs{IsEspressoOnly: true} // one grind, so a variant is chosen
	page := renderProduct(t, f.props)

	assert.Contains(t, page, "First bag $8.10, then $16.20 a bag. Cancel anytime.")
	for _, b := range buyButtons(page) {
		assert.Equal(t, "Start my Daily Grind · $8.10 today", b)
	}
	assert.Contains(t, page, `data-offer="{&#34;cap&#34;:3000,&#34;ship&#34;:true,&#34;type&#34;:&#34;percentage&#34;,&#34;value&#34;:50}"`, "the script gets the code's terms, for other sizes")

	// Without a code: the member price.
	f.props.Offer = nil
	for _, b := range buyButtons(renderProduct(t, f.props)) {
		assert.Equal(t, "Start my Daily Grind · $16.20", b)
	}
}

func TestProductPageWordsFromTheSpec(t *testing.T) {
	page := renderProduct(t, chopTop().props)
	assert.Regexp(t, regexp.MustCompile(`(?s)<h1[^>]*>\s*Chop Top\s*<span[^>]*>Dark roast coffee</span>\s*</h1>`), page)
	assert.Contains(t, page, "Dark chocolate and raisin. Big body, no bite.")
	assert.Contains(t, page, `<h2 id="product-question"`)
	assert.Contains(t, page, "Is Chop Top bitter?")
	assert.Contains(t, page, "Roasted to order. Out the door in 1 to 3 business days.")

	// Tastes like and the price come before the buy box; the description after.
	assert.Less(t, strings.Index(page, "Big body, no bite."), strings.Index(page, `id="price-display"`))
	assert.Less(t, strings.Index(page, `id="price-display"`), strings.Index(page, `id="purchase-section"`))

	// White coffee waits on wording: no question for Rev It Up, and its H1
	// doesn't say it.
	rev := newCoffeeFixture("rev-it-up", "Rev It Up", []string{"1lb"}, map[string]int{"1lb": 1800})
	revPage := renderProduct(t, rev.props)
	assert.NotContains(t, revPage, "product-question")
	assert.NotContains(t, strings.ToLower(revPage), "white coffee")

	// Cascadia names the confirmed process, not the spec's placeholder.
	cas := newCoffeeFixture("cascadia", "Cascadia", []string{"12oz"}, map[string]int{"12oz": 1800})
	casPage := renderProduct(t, cas.props)
	assert.Contains(t, casPage, "Swiss Water Process")
	assert.NotContains(t, casPage, "WAITING")
}

func TestLighterDarkerScale(t *testing.T) {
	l, d, on := LighterDarkerSlugs("ethiopia")
	assert.Equal(t, []any{"", "bike-blend", true}, []any{l, d, on}, "lightest end: one card")
	l, d, on = LighterDarkerSlugs("chop-top")
	assert.Equal(t, []any{"guatemala", "", true}, []any{l, d, on}, "darkest end: one card")
	l, d, _ = LighterDarkerSlugs("cascadia")
	assert.Equal(t, []any{"cloud-9", "2-stroke"}, []any{l, d})
	_, _, on = LighterDarkerSlugs("rev-it-up")
	assert.False(t, on)
	assert.True(t, OffTheScale("rev-it-up"))

	// One card renders alone; Cascadia's card carries DECAF.
	f := chopTop()
	f.props.PrevProduct = &ProductNav{Title: "Cascadia", Slug: "cascadia", RoastLevel: "medium", Coffee: &CoffeeAttrs{IsDecaf: true}}
	f.props.RoastBased = true
	page := renderProduct(t, f.props)
	assert.Contains(t, page, "Lighter or")
	assert.Contains(t, page, `href="/catalog/cascadia"`)
	assert.Contains(t, page, ">Decaf</span>")
}

func TestSizeHelpers(t *testing.T) {
	assert.Equal(t, 12.0, sizeOunces("12oz"))
	assert.Equal(t, 80.0, sizeOunces("5 lb"))
	assert.Equal(t, 16.0, sizeOunces("1lbs"))
	assert.Equal(t, 0.0, sizeOunces("mug"))
}

// A code that only ships free takes nothing off the bag: no "First bag
// $16.20, then $16.20", no "today" on the button.
func TestFreeShippingOnlyCode(t *testing.T) {
	f := chopTop()
	f.props.StartInDailyGrind = true
	f.props.Coffee = &CoffeeAttrs{IsEspressoOnly: true}
	f.props.Offer = &GrindOffer{Discount: &domain.Discount{Type: domain.DiscountTypePercentage, Value: 0, FreeShipping: true}}
	page := renderProduct(t, f.props)

	assert.Contains(t, page, "$16.20 a bag. Save 10%. First bag ships free. Cancel anytime.")
	assert.NotContains(t, page, "First bag $")
	for _, b := range buyButtons(page) {
		assert.Equal(t, "Start my Daily Grind · $16.20", b)
	}
}

// Descriptions are typed in admin as paragraphs split by blank lines; the
// page keeps the breaks.
func TestDescriptionKeepsItsParagraphs(t *testing.T) {
	f := chopTop()
	f.props.Product.Description = "Custom built.\n\nThree origins."
	page := renderProduct(t, f.props)
	assert.Regexp(t, regexp.MustCompile(`<p class="[^"]*whitespace-pre-line">Custom built.\n\nThree origins.</p>`), page)
}

func TestBuySummary(t *testing.T) {
	rows := []buyRow{
		{Heading: "Size", Chips: []buyChip{{Label: "12oz", Selected: true}, {Label: "3 lb"}}},
		{Heading: "Grind", Grind: true, Chips: []buyChip{{Label: "Whole bean"}, {Label: "Ground for drip", Selected: true}}},
	}
	plan := &domain.SubscriptionPlan{Interval: domain.SubscriptionIntervalEvery14Days, IntervalCount: 1}

	assert.Equal(t, "12oz · Ground for drip", buySummary(rows, false, plan), "one bag leaves the cadence off")
	assert.Equal(t, "12oz · Ground for drip · "+strings.ToLower(cadenceLabel(*plan)), buySummary(rows, true, plan))

	rows[1].Chips[1].Selected = false
	assert.Equal(t, "12oz", buySummary(rows, false, nil), "an unpicked row says nothing")
}

// The phone bar says what it's about to buy, rendered on the page, not only
// once the script runs.
func TestPhoneBarSaysWhatsPicked(t *testing.T) {
	summary := func(page string) string {
		m := regexp.MustCompile(`(?s)id="mobile-buy-bar".*?<p\s+data-buy-summary\s+class="([^"]*)"[^>]*>(.*?)</p>`).FindStringSubmatch(page)
		require.NotNil(t, m, "the bar renders its summary line")
		if strings.Contains(m[1], "hidden") {
			return "(hidden)"
		}
		return m[2]
	}

	assert.Equal(t, "12oz", summary(renderProduct(t, chopTop().props)), "no grind picked yet: just the size")

	f := chopTop()
	f.props.StartInDailyGrind = true
	assert.Equal(t, "12oz · "+strings.ToLower(cadenceLabel(f.plans[domain.SubscriptionIntervalEvery14Days])), summary(renderProduct(t, f.props)), "Daily Grind mode adds the cadence")

	e := newCoffeeFixture("rev-it-up", "Rev It Up", []string{"1lb", "3lb"}, map[string]int{"1lb": 1800, "3lb": 6480})
	e.props.Coffee = &CoffeeAttrs{IsEspressoOnly: true, RoastLevel: "blonde"}
	assert.Equal(t, "1 lb · Ground for espresso", summary(renderProduct(t, e.props)))
}
