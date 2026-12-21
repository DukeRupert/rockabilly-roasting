package storefront

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/ui/layouts"
)

// The Daily Grind page against the ads-launch spec's seven screens.

func grindCard(slug, title, roast string, price int, c *CoffeeAttrs) SubscriptionProductCard {
	if c == nil {
		c = &CoffeeAttrs{}
	}
	c.RoastLevel = roast
	return SubscriptionProductCard{
		Product:     domain.Product{ID: uuid.New(), Slug: slug, Title: title},
		BasePrice:   &price,
		MaxDiscount: 10,
		Coffee:      c,
	}
}

func grindShelfFixture() []SubscriptionProductCard {
	return []SubscriptionProductCard{
		grindCard("cascadia", "Cascadia", "medium", 1800, &CoffeeAttrs{IsDecaf: true, OriginType: "blend"}),
		grindCard("rev-it-up", "Rev It Up", "blonde", 1800, &CoffeeAttrs{IsEspressoOnly: true, Regions: []string{"Brazil"}}),
		grindCard("ethiopia", "Ethiopia", "light", 1800, &CoffeeAttrs{Regions: []string{"Ethiopia"}}),
		grindCard("chop-top", "Chop Top", "dark", 1800, nil),
		grindCard("2-stroke", "2-Stroke", "medium-dark", 1800, nil),
		grindCard("guatemala", "Guatemala", "medium-dark", 1800, nil),
		grindCard("bike-blend", "Bike Blend", "medium", 1800, &CoffeeAttrs{OriginType: "blend", Regions: []string{"Ethiopia"}}),
		grindCard("cloud-9", "Cloud 9", "medium", 1800, nil),
		grindCard("house-new", "House New", "medium", 1800, nil),
	}
}

func grindCostsFixture() GrindCosts {
	return GrindCosts{BagCents: 1800, DiscountPct: 10, Shipping: "$6 an order, free at $50 or more", Size3lb: 6480, Size5lb: 9600}
}

func welcomeOffer() *GrindOffer {
	cap := 3000
	return &GrindOffer{Discount: &domain.Discount{Type: domain.DiscountTypePercentage, Value: 50, MaxDiscountCents: &cap, FreeShipping: true}}
}

func renderGrind(t *testing.T, props SubscriptionsPageProps) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, SubscriptionsContent(props).Render(context.Background(), &buf))
	return buf.String()
}

func TestGrindShelfOrder(t *testing.T) {
	starters, more := grindShelf(grindShelfFixture())
	var s, m []string
	for _, c := range starters {
		s = append(s, c.Product.Slug)
	}
	for _, c := range more {
		m = append(m, c.Product.Slug)
	}
	assert.Equal(t, []string{"chop-top", "2-stroke", "ethiopia"}, s)
	assert.Equal(t, []string{"bike-blend", "cloud-9", "guatemala", "rev-it-up", "cascadia", "house-new"}, m,
		"the spec's five in order, then any coffee the spec doesn't know")
}

func TestGrindOfferLine(t *testing.T) {
	costs := grindCostsFixture()
	assert.Equal(t, "", grindOfferLine(nil, costs))
	assert.Equal(t, "First bag $8.10, not $18.00. Shipped free.", grindOfferLine(welcomeOffer(), costs))

	ref := welcomeOffer()
	ref.Referral, ref.Referrer = true, "Dana"
	assert.Equal(t, "Dana sent you. First bag $8.10, not $18.00. Shipped free.", grindOfferLine(ref, costs))
	ref.Referrer = ""
	assert.Equal(t, "A friend sent you. First bag $8.10, not $18.00. Shipped free.", grindOfferLine(ref, costs))

	paid := welcomeOffer()
	paid.Discount.FreeShipping = false
	assert.Equal(t, "First bag $8.10, not $18.00.", grindOfferLine(paid, costs), "no shipping claim the code doesn't make")
}

func TestGrindShippingLine(t *testing.T) {
	fifty := 5000
	zero := 0
	assert.Equal(t, "$6 an order, free at $50 or more", GrindShippingLine(true, 600, &fifty))
	assert.Equal(t, "$6 an order", GrindShippingLine(true, 600, nil))
	assert.Equal(t, "Free", GrindShippingLine(true, 0, nil))
	assert.Equal(t, "Free", GrindShippingLine(true, 600, &zero))
	assert.Equal(t, "Shown at checkout", GrindShippingLine(false, 600, &fifty))
}

func TestGrindBestPerCup(t *testing.T) {
	assert.True(t, grindCostsFixture().bestPerCup())
	assert.False(t, GrindCosts{BagCents: 1800, Size3lb: 6480}.bestPerCup(), "no 5 lb bag, no claim")
	assert.False(t, GrindCosts{BagCents: 1800, Size3lb: 4000, Size5lb: 9600}.bestPerCup(), "the 3 lb is cheaper per ounce")
	assert.False(t, GrindCosts{BagCents: 1000, Size5lb: 9600}.bestPerCup(), "the 12oz is cheaper per ounce")
}

func TestGrindPageWithoutACode(t *testing.T) {
	page := renderGrind(t, SubscriptionsPageProps{Products: grindShelfFixture(), Costs: grindCostsFixture()})

	assert.Contains(t, page, "The Daily Grind Coffee Club.")
	assert.Contains(t, page, "Coffee that isn't roasted until you order it.")
	assert.NotContains(t, page, "data-offer-line", "no code, no offer line")
	assert.NotContains(t, page, "Your first bag, with your code", "no code, no first-bag row")
	assert.Equal(t, 9, strings.Count(page, "$16.20 a bag with The Daily Grind"), "every card shows the member price")

	// One filled button on the whole page: the hero's.
	assert.Equal(t, 1, strings.Count(page, "bg-rust"), "one filled button")
	assert.Contains(t, page, `href="#start"`)

	// Stamps on the cards the spec names.
	assert.Contains(t, page, ">Decaf</span>")
	assert.Contains(t, page, ">Espresso only</span>")
	// Blends say Blend, never their first country.
	assert.Regexp(t, regexp.MustCompile(`(?s)>Blend</p>\s*<p[^>]*>Bike Blend</p>`), page)

	// Held until approved: proof, the promise, the signed line.
	for _, held := range []string{"From the regulars", "14 days", "on us", "I roast it"} {
		assert.NotContains(t, page, held)
	}
	// True since the renewal heads-up email shipped.
	assert.Contains(t, page, "We email you a few days before each one")

	// Cost table read from the figures, and the size line only when true.
	assert.Contains(t, page, "$6 an order, free at $50 or more")
	assert.Contains(t, page, "3 lb is $64.80 and 5 lb is $96.00 before your 10% off.")
	assert.Equal(t, 2, strings.Count(page, "The 5 lb bag is the best price per cup."))

	// No video configured: no player, no hero video, the film's words stay.
	assert.NotContains(t, page, "<video")
	assert.Regexp(t, regexp.MustCompile(`(?s)<section[^>]*aria-label="Why it tastes different"[^>]*>.*?Because the other stuff has been sitting\.`), page,
		"the film's words keep their section without the film")
	assert.NotContains(t, page, "unknown-type", "every class renders as a class")

	// The hero box's shape is in the page, not only in the stylesheet: a tab
	// open across a release keeps its old output.css (hx-boost never reloads
	// the <head>), and with that the box collapsed to zero height.
	assert.Regexp(t, regexp.MustCompile(`\.grind-hero-box \{[^}]*aspect-ratio: 1170 / 1600`), page)
	assert.Contains(t, page, `<div class="grind-hero-box">`)

	// Every FAQ answer is in the HTML.
	for _, qa := range grindFAQ(10, nil) {
		assert.Contains(t, page, qa.Q)
	}
}

func TestGrindPageWithACode(t *testing.T) {
	page := renderGrind(t, SubscriptionsPageProps{Products: grindShelfFixture(), Costs: grindCostsFixture(), Offer: welcomeOffer()})
	assert.Contains(t, page, "First bag $8.10, not $18.00. Shipped free.")
	assert.Contains(t, page, "Your first bag, with your code")
	assert.Equal(t, 9, strings.Count(page, "First bag $8.10, then $16.20"))
}

func TestGrindPageVideo(t *testing.T) {
	page := renderGrind(t, SubscriptionsPageProps{Products: grindShelfFixture(), Costs: grindCostsFixture(), VideoBaseURL: "https://media.example/site/daily-grind/"})

	hero := regexp.MustCompile(`(?s)<video id="grind-hero-video"[^>]*>`).FindString(page)
	require.NotEmpty(t, hero)
	for _, attr := range []string{"muted", "playsinline", `preload="none"`} {
		assert.Contains(t, hero, attr)
	}
	for _, never := range []string{"autoplay", "loop", "controls"} {
		assert.NotContains(t, hero, never, "the hero video starts from script, after the page is usable")
	}
	assert.Contains(t, page, `aria-label="Pause background video"`)
	assert.Contains(t, page, "prefers-reduced-motion")
	assert.Contains(t, page, "saveData")

	films := regexp.MustCompile(`(?s)<video class="[^"]*"[^>]*controls[^>]*>`).FindAllString(page, -1)
	require.Len(t, films, 2, "one film player per shape")
	for _, f := range films {
		assert.Contains(t, f, `preload="none"`)
		assert.NotContains(t, f, "autoplay")
	}
	assert.Contains(t, page, "https://media.example/site/daily-grind/green-bean-to-door-1920x1080-no-captions.mp4")
}

func TestGrindPageLayout(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, SubscriptionsPage(SubscriptionsPageProps{Costs: grindCostsFixture()}).Render(
		layouts.WithPromoBanners(context.Background(), func() []domain.PromoBanner {
			return []domain.PromoBanner{{Text: "Strip offer XYZ", Href: "/catalog"}}
		}), &buf))
	page := buf.String()
	// The strip is in the page (so a boosted navigation away can show it)
	// but hidden, and the content carries the marker the swap hook reads.
	assert.Regexp(t, regexp.MustCompile(`<div id="promo-strip" class="hidden">\s*<aside aria-label="Current offers"`), page, "the offer strip is off on this page")
	assert.Contains(t, page, "<div data-hide-promo-strip hidden>")
	assert.Contains(t, page, "htmx:afterSettle")
	assert.Contains(t, page, "htmx:historyRestore")

	// The content alone (what a boosted navigation swaps in) carries the
	// marker too.
	content := renderGrind(t, SubscriptionsPageProps{Costs: grindCostsFixture()})
	assert.Contains(t, content, "<div data-hide-promo-strip hidden>")
	assert.Contains(t, page, `href="/static/daily-grind/daily-grind-hero-A-the-drop-phone-1170x1600.webp" type="image/webp" media="(max-width: 767px)"`)
	assert.Contains(t, page, `media="(min-width: 768px)"`)
}

func TestJoinNotes(t *testing.T) {
	assert.Equal(t, "Berry, citrus", joinNotes([]string{"berry", " citrus "}))
	assert.Equal(t, "", joinNotes([]string{"", " "}))
	assert.Equal(t, "", joinNotes(nil))
}

func TestOtherPagesKeepTheStrip(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, ShippingPage(ShippingProps{}).Render(
		layouts.WithPromoBanners(context.Background(), func() []domain.PromoBanner {
			return []domain.PromoBanner{{Text: "Strip offer XYZ", Href: "/catalog"}}
		}), &buf))
	page := buf.String()
	assert.Regexp(t, regexp.MustCompile(`<div id="promo-strip" class="">\s*<aside aria-label="Current offers"`), page)
	assert.Contains(t, page, "Strip offer XYZ")
	assert.NotContains(t, page, "<div data-hide-promo-strip", "no marker, so a swap onto this page shows the strip")
}

func TestGrindAnswersReadThePlans(t *testing.T) {
	// In the order the plans query returns them (by name), plus the
	// dev-only plan, which never reaches a customer.
	plans := []domain.SubscriptionPlan{
		{Interval: domain.SubscriptionIntervalEvery14Days, DiscountPct: 15},
		{Interval: domain.SubscriptionIntervalEvery30Days, DiscountPct: 15},
		{Interval: domain.SubscriptionIntervalEvery2Minutes, DiscountPct: 15},
		{Interval: domain.SubscriptionIntervalEvery7Days, DiscountPct: 15},
	}
	page := renderGrind(t, SubscriptionsPageProps{Plans: plans, Costs: GrindCosts{BagCents: 1800, DiscountPct: 15}})
	assert.Contains(t, page, "Members get 15% off every bag.")
	assert.Contains(t, page, "You choose: every week, every 2 weeks or every month.", "shortest first")
	assert.NotContains(t, page, "10%")

	assert.Equal(t, "Right now, every 2 weeks. Change it whenever you want.", grindCadenceAnswer(plans[:1]))
	assert.Contains(t, grindMetaDescription(15), "15% off every bag")
	assert.NotContains(t, grindMetaDescription(0), "%")
	assert.NotContains(t, grindMetaDescription(0), "member pricing", "no saving claimed when there is none")
	for _, qa := range grindFAQ(0, plans) {
		assert.NotContains(t, qa.A, "Members", "no saving claimed when there is none")
	}
}
