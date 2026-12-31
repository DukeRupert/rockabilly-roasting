package storefront

import (
	"fmt"
	"sort"
	"strings"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/ui/layouts"
)

// The Daily Grind page (/subscriptions) follows the ads-launch spec's seven
// phone screens: hero, three starter cards, the green-bean film, proof (held
// until there are two approved quotes), the cost table, the questions, and
// five more coffees. Every price on it is read from the catalog and the
// plans; the only figures written into the copy are the ones no setting
// holds.

// grindStarterSlugs are the three starter cards, in the spec's order. A
// coffee that is off sale is skipped, not replaced.
var grindStarterSlugs = []string{"chop-top", "2-stroke", "ethiopia"}

// grindMoreSlugs is the spec's order for "Five more". Any other subscribable
// coffee follows them, so a new coffee still shows up somewhere.
var grindMoreSlugs = []string{"bike-blend", "cloud-9", "guatemala", "rev-it-up", "cascadia"}

// grindStarterCopy is each starter card's question and taste line.
var grindStarterCopy = map[string]struct{ Question, Taste string }{
	"chop-top": {"Drink it black and strong?", "Dark chocolate and raisin. Big body, no bite."},
	"2-stroke": {"Add cream, want it smooth?", "Toasted nuts and chocolate. Buttery finish."},
	"ethiopia": {"Like it light and lively?", "Lemon, berry, a little floral. Clean."},
}

// GrindOffer is the welcome, referral or cold code a visitor arrived with,
// already checked as usable on a signup. Nil when there is none: the hero
// then shows no offer line and the cards show the member price alone.
type GrindOffer struct {
	Discount *domain.Discount
	// Referral is set for a member's referral code; Referrer is that
	// member's first name, "" when the account has none.
	Referral bool
	Referrer string
}

// firstBag is what the first bag costs with the code, from its member price:
// a signup prices the code against the plan-discounted lines.
func (o *GrindOffer) firstBag(memberCents int) int {
	if o == nil || o.Discount == nil {
		return memberCents
	}
	return memberCents - o.Discount.AmountOff(memberCents)
}

// GrindCosts are the figures in "The math, no fine print".
type GrindCosts struct {
	BagCents    int    // a 12oz bag bought once
	DiscountPct int    // the plans' discount
	Shipping    string // the shipping row's value, from the shipping settings
	Size3lb     int    // 3 lb bag, before the member discount; 0 when not sold
	Size5lb     int    // 5 lb bag, likewise
}

func (c GrindCosts) memberCents() int { return discountedPrice(c.BagCents, c.DiscountPct) }

// bestPerCup reports whether the 5 lb bag beats the 12oz and the 3 lb on
// price per ounce, so "the best price per cup" is only said when it is so.
func (c GrindCosts) bestPerCup() bool {
	if c.Size5lb == 0 || c.BagCents == 0 {
		return false
	}
	per5 := float64(c.Size5lb) / 80
	if per5 >= float64(c.BagCents)/12 {
		return false
	}
	return c.Size3lb == 0 || per5 < float64(c.Size3lb)/48
}

// GrindShippingLine is the cost table's shipping row, from the same settings
// checkout charges by. known is false when they could not be read.
func GrindShippingLine(known bool, flatCents int, thresholdCents *int) string {
	switch {
	case !known:
		return "Shown at checkout"
	case flatCents == 0 || (thresholdCents != nil && *thresholdCents <= 0):
		return "Free"
	case thresholdCents != nil:
		return fmt.Sprintf("%s an order, free at %s or more", formatDollarsShort(flatCents), formatDollarsShort(*thresholdCents))
	default:
		return fmt.Sprintf("%s an order", formatDollarsShort(flatCents))
	}
}

// grindOfferLine is the hero's offer line, or "" without an offer:
// "[Name] sent you. First bag $8.10, not $18.00. Shipped free."
func grindOfferLine(o *GrindOffer, costs GrindCosts) string {
	if o == nil || o.Discount == nil || costs.BagCents == 0 {
		return ""
	}
	line := fmt.Sprintf("First bag %s, not %s.", formatCents(o.firstBag(costs.memberCents())), formatCents(costs.BagCents))
	if o.Referral {
		who := "A friend"
		if o.Referrer != "" {
			who = o.Referrer
		}
		line = who + " sent you. " + line
	}
	if o.Discount.FreeShipping {
		line += " Shipped free."
	}
	return line
}

// grindCardPrice is a coffee card's one price line.
func grindCardPrice(card SubscriptionProductCard, o *GrindOffer) string {
	if card.BasePrice == nil {
		return ""
	}
	member := discountedPrice(*card.BasePrice, card.MaxDiscount)
	if o != nil && o.Discount != nil {
		return fmt.Sprintf("First bag %s, then %s", formatCents(o.firstBag(member)), formatCents(member))
	}
	return fmt.Sprintf("%s a bag with The Daily Grind", formatCents(member))
}

// grindShelf splits the subscribable coffees into the starter cards and
// "Five more", each in the spec's order.
func grindShelf(cards []SubscriptionProductCard) (starters, more []SubscriptionProductCard) {
	bySlug := make(map[string]SubscriptionProductCard, len(cards))
	for _, c := range cards {
		bySlug[c.Product.Slug] = c
	}
	placed := map[string]bool{}
	for _, slug := range grindStarterSlugs {
		if c, ok := bySlug[slug]; ok {
			starters = append(starters, c)
			placed[slug] = true
		}
	}
	for _, slug := range grindMoreSlugs {
		if c, ok := bySlug[slug]; ok {
			more = append(more, c)
			placed[slug] = true
		}
	}
	for _, c := range cards {
		if !placed[c.Product.Slug] {
			more = append(more, c)
		}
	}
	return starters, more
}

// cardOriginLabel is a coffee card's eyebrow: "Blend" for a blend, never the
// first of its countries, which reads as a single origin.
func cardOriginLabel(c *CoffeeAttrs) string {
	if c == nil {
		return ""
	}
	if c.OriginType == "blend" {
		return "Blend"
	}
	if len(c.Regions) > 0 {
		return c.Regions[0]
	}
	return ""
}

// The hero still's files, served from /static.
const (
	grindHeroPhoneWebP   = "/static/daily-grind/daily-grind-hero-A-the-drop-phone-1170x1600.webp"
	grindHeroPhoneJPG    = "/static/daily-grind/daily-grind-hero-A-the-drop-phone-1170x1600.jpg"
	grindHeroDesktopWebP = "/static/daily-grind/daily-grind-hero-A-the-drop-desktop-2400x1200.webp"
	grindHeroDesktopJPG  = "/static/daily-grind/daily-grind-hero-A-the-drop-desktop-2400x1200.jpg"
)

// grindHeroPreloads are the hero still's preload links, one per breakpoint,
// so the phone never downloads the desktop file or the other way round.
func grindHeroPreloads() []layouts.Preload {
	return []layouts.Preload{
		{Href: grindHeroPhoneWebP, Type: "image/webp", Media: "(max-width: 767px)"},
		{Href: grindHeroDesktopWebP, Type: "image/webp", Media: "(min-width: 768px)"},
	}
}

// grindQA is one question and its answer, both in the HTML.
type grindQA struct{ Q, A string }

// grindFAQ is "Questions people ask first". Every claim is one the shop
// does today: six skips is domain.SubscriptionMaxSkipIntervals, and the
// discount and the cadences are read from the live plans, so a plan change
// in admin can't leave the answers saying something else, and "We email you
// a few days before each one" is the renewal heads-up (app.HeadsUpLead).
// One of the spec's lines waits: "What if I don't like it?" (the promise
// isn't approved).
func grindFAQ(pct int, plans []domain.SubscriptionPlan) []grindQA {
	members := ""
	if pct > 0 {
		members = fmt.Sprintf(" Members get %d%% off every bag.", pct)
	}
	qas := []grindQA{
		{"What is The Daily Grind?", "The Daily Grind is the coffee club from Rockabilly Roasting Co. It's a coffee subscription: you pick a coffee and how often you want it, and we roast it to order in Kennewick, Washington and send it on that schedule." + members},
		{"Can I cancel?", "Yes, anytime, from your account. Two clicks. No phone call. There's no minimum, so you can cancel after one bag."},
		{"Can I skip a delivery or take a break?", "Yes. Skip up to six shipments or pause the whole thing from your account. You're only charged for coffee we send."},
		{"How often does it ship?", grindCadenceAnswer(plans)},
		{"Can I switch coffees?", "Yes. Add a different coffee to your next shipment from your account, and drop the old one if you like."},
		{"How fresh is it?", "Every bag is roasted to order. We roast and ship within 1 to 3 business days, and delivery usually takes 2 to 5 business days after that."},
		{"When am I charged?", "When you sign up, for your first bag. After that, on each delivery date. We email you a few days before each one, and your account always shows the next date and the amount."},
		{"Do you grind it?", "If you want. Choose whole bean if you have a grinder, or have us grind it for drip, French press or espresso."},
		{"Can I send it to someone else?", "Yes. Put their address in as the shipping address."},
	}
	return qas
}

// cadenceDays orders the cadences shortest first. The dev-only two-minute
// plan has no place on a customer page and is left out.
var cadenceDays = map[domain.SubscriptionInterval]int{
	domain.SubscriptionIntervalEvery7Days:  7,
	domain.SubscriptionIntervalEvery14Days: 14,
	domain.SubscriptionIntervalEvery21Days: 21,
	domain.SubscriptionIntervalEvery30Days: 30,
	domain.SubscriptionIntervalEvery42Days: 42,
	domain.SubscriptionIntervalEvery60Days: 60,
	domain.SubscriptionIntervalEvery90Days: 90,
}

// grindCadenceAnswer lists the plans' cadences in words, shortest first:
// "You choose: every week, every 2 weeks or every month." The plans query
// sorts by name, which would read "every 2 weeks, …, every week".
func grindCadenceAnswer(plans []domain.SubscriptionPlan) string {
	sorted := make([]domain.SubscriptionPlan, 0, len(plans))
	for _, p := range plans {
		if _, ok := cadenceDays[p.Interval]; ok {
			sorted = append(sorted, p)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool { return cadenceDays[sorted[i].Interval] < cadenceDays[sorted[j].Interval] })
	var names []string
	seen := map[string]bool{}
	for _, p := range sorted {
		n := strings.ToLower(subscriptionIntervalLabel(p.Interval, p.IntervalCount))
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		names = append(names, n)
	}
	switch len(names) {
	case 0:
		return "You choose how often, and change it whenever you want."
	case 1:
		return "Right now, " + names[0] + ". Change it whenever you want."
	}
	return "You choose: " + strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1] + ". Change it whenever you want."
}

// grindMetaDescription is the search snippet, with the live discount.
func grindMetaDescription(pct int) string {
	save := ""
	if pct > 0 {
		save = fmt.Sprintf(" %d%% off every bag,", pct)
	}
	return "The Daily Grind coffee club from Rockabilly Roasting Co. in Kennewick, WA. Roasted to order," + save + " no fee. Pause, skip or cancel anytime."
}

// joinNotes lists tasting notes as a sentence fragment: "Berry, citrus, floral".
func joinNotes(notes []string) string {
	var kept []string
	for _, n := range notes {
		if n = strings.TrimSpace(n); n != "" {
			kept = append(kept, n)
		}
	}
	out := strings.Join(kept, ", ")
	if out == "" {
		return ""
	}
	return strings.ToUpper(out[:1]) + out[1:]
}
