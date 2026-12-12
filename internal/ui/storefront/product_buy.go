package storefront

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dukerupert/hiri/internal/domain"
)

// The product page's buy box follows the ads-launch spec: size chips, grind
// chips with none picked, "One bag" or "The Daily Grind", a cadence dropdown
// in Daily Grind mode, and one button whose label carries the choice and the
// price. On a phone that button lives only in the bar fixed to the bottom.
// Everything here renders the page's first state on the server (so it reads
// right before any script runs, and tests can see it); buyBoxScript keeps it
// right as the visitor changes things.

type buyChip struct {
	ID       string
	Label    string
	Selected bool
}

type buyRow struct {
	OptionID string
	Heading  string
	Grind    bool
	Chips    []buyChip
}

// buyRows are the chip rows in the spec's order: size first, grind last,
// anything else between. A chip no sellable variant uses is left out
// rather than shown struck through.
func buyRows(props ProductDetailProps) []buyRow {
	used := map[string]bool{}
	for _, e := range props.VariantMap {
		for _, id := range e.OptionValueIDs {
			used[id] = true
		}
	}
	defaultIDs := defaultOptionValueIDSet(props.Variants, props.VariantMap)
	espressoOnly := props.Coffee != nil && props.Coffee.IsEspressoOnly

	var size, other, grind []buyRow
	for _, ow := range props.Options {
		var vals []domain.ProductOptionValue
		for _, v := range buyBoxValues(ow.Option, ow.Values, espressoOnly) {
			if used[v.ID.String()] {
				vals = append(vals, v)
			}
		}
		if len(vals) == 0 {
			continue
		}
		picked := preselected(ow.Option, vals, defaultIDs)
		row := buyRow{OptionID: ow.Option.ID.String(), Heading: optionHeading(ow.Option), Grind: isGrindOption(ow.Option)}
		for _, v := range vals {
			row.Chips = append(row.Chips, buyChip{ID: v.ID.String(), Label: optionChipLabel(ow.Option, v), Selected: v.ID.String() == picked})
		}
		switch {
		case isSizeOption(ow.Option):
			size = append(size, row)
		case row.Grind:
			grind = append(grind, row)
		default:
			other = append(other, row)
		}
	}
	return append(append(size, other...), grind...)
}

// startingVariant is the variant the page's first state points at: the one
// matching every preselected chip, or "" while a row (the grind) is unpicked.
// A product with no option rows is its default variant.
func startingVariant(props ProductDetailProps, rows []buyRow) string {
	if len(rows) == 0 {
		return defaultVariantID(props.Variants)
	}
	var picked []string
	for _, r := range rows {
		for _, c := range r.Chips {
			if c.Selected {
				picked = append(picked, c.ID)
			}
		}
	}
	if len(picked) != len(rows) {
		return ""
	}
	for vid, e := range props.VariantMap {
		if len(e.OptionValueIDs) != len(picked) {
			continue
		}
		all := true
		for _, p := range picked {
			if !containsString(e.OptionValueIDs, p) {
				all = false
				break
			}
		}
		if all {
			return vid
		}
	}
	return ""
}

// startingPrice is the price the page shows first: the starting variant's,
// else the cheapest variant that has the preselected size, else the default.
func startingPrice(props ProductDetailProps, rows []buyRow) int {
	if vid := startingVariant(props, rows); vid != "" {
		if e, ok := props.VariantMap[vid]; ok && e.Price != nil {
			return *e.Price
		}
	}
	var picked []string
	for _, r := range rows {
		for _, c := range r.Chips {
			if c.Selected {
				picked = append(picked, c.ID)
			}
		}
	}
	best := -1
	for _, e := range props.VariantMap {
		if e.Price == nil {
			continue
		}
		ok := true
		for _, p := range picked {
			if !containsString(e.OptionValueIDs, p) {
				ok = false
				break
			}
		}
		if ok && (best < 0 || *e.Price < best) {
			best = *e.Price
		}
	}
	if best >= 0 {
		return best
	}
	if props.DefaultPrice != nil {
		return *props.DefaultPrice
	}
	return 0
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// defaultPlan is the cadence the dropdown starts on: the one most active
// members are on (DefaultPlanID, set by the handler), else every 2 weeks,
// else the first plan.
func defaultPlan(props ProductDetailProps) *domain.SubscriptionPlan {
	for i := range props.SubscriptionPlans {
		if props.SubscriptionPlans[i].ID.String() == props.DefaultPlanID {
			return &props.SubscriptionPlans[i]
		}
	}
	for i := range props.SubscriptionPlans {
		if props.SubscriptionPlans[i].Interval == domain.SubscriptionIntervalEvery14Days {
			return &props.SubscriptionPlans[i]
		}
	}
	if len(props.SubscriptionPlans) > 0 {
		return &props.SubscriptionPlans[0]
	}
	return nil
}

func planPct(p *domain.SubscriptionPlan) int {
	if p == nil {
		return 0
	}
	return p.DiscountPct
}

// cadenceLabel is a plan in the dropdown's words: "Every 2 weeks".
func cadenceLabel(p domain.SubscriptionPlan) string {
	l := subscriptionIntervalLabel(p.Interval, p.IntervalCount)
	if l == "" {
		return ""
	}
	return l[:1] + strings.ToLower(l[1:])
}

// buySummary is the phone bar's line above its button: what's picked, and in
// Daily Grind mode how often ("12oz · Ground for drip · every 2 weeks"). On
// a phone the chips are usually scrolled away by the time the thumb reaches
// the button, so the bar says what it's about to buy. buyBoxScript builds
// the same string as picks change.
func buySummary(rows []buyRow, grindMode bool, plan *domain.SubscriptionPlan) string {
	var parts []string
	for _, row := range rows {
		for _, c := range row.Chips {
			if c.Selected {
				parts = append(parts, c.Label)
			}
		}
	}
	if grindMode && plan != nil {
		if l := cadenceLabel(*plan); l != "" {
			parts = append(parts, strings.ToLower(l))
		}
	}
	return strings.Join(parts, " · ")
}

// dailyGrindChoiceLine is the line beside "The Daily Grind": with a code
// that takes money off, the first bag's price; otherwise the member price and
// the saving, said once, and "First bag ships free." for a code that only
// waives shipping.
func dailyGrindChoiceLine(base, pct int, offer *GrindOffer) string {
	member := discountedPrice(base, pct)
	if first, ok := offerFirstBag(offer, member); ok {
		return fmt.Sprintf("First bag %s, then %s a bag. Cancel anytime.", formatCents(first), formatCents(member))
	}
	line := formatCents(member) + " a bag."
	if pct > 0 {
		line += fmt.Sprintf(" Save %d%%.", pct)
	}
	if offer != nil && offer.Discount != nil && offer.Discount.FreeShipping {
		line += " First bag ships free."
	}
	return line + " Cancel anytime."
}

// offerFirstBag is the first bag's price with the code, and whether the code
// takes anything off it at all (a free-shipping-only code doesn't).
func offerFirstBag(offer *GrindOffer, member int) (int, bool) {
	if offer == nil || offer.Discount == nil {
		return member, false
	}
	first := offer.firstBag(member)
	return first, first < member
}

// buyButtonLabel is the one button's words for a state. variantChosen is
// false while a row is unpicked; missing names that row ("grind").
func buyButtonLabel(grindMode, variantChosen bool, missing string, base, pct int, offer *GrindOffer) string {
	if !variantChosen {
		if missing == "" {
			missing = "grind"
		}
		return "Pick a " + missing
	}
	if !grindMode {
		return "Add to cart · " + formatCents(base)
	}
	member := discountedPrice(base, pct)
	if first, ok := offerFirstBag(offer, member); ok {
		return "Start my Daily Grind · " + formatCents(first) + " today"
	}
	return "Start my Daily Grind · " + formatCents(member)
}

// missingRow names the first unpicked row for "Pick a …", in lowercase.
func missingRow(rows []buyRow) string {
	for _, r := range rows {
		picked := false
		for _, c := range r.Chips {
			if c.Selected {
				picked = true
				break
			}
		}
		if !picked {
			return strings.ToLower(r.Heading)
		}
	}
	return ""
}

// buyOfferJSON hands the visitor's code to the script, so the first-bag
// price follows the size: the same arithmetic as domain.Discount.AmountOff.
func buyOfferJSON(offer *GrindOffer) string {
	if offer == nil || offer.Discount == nil {
		return ""
	}
	d := offer.Discount
	b, _ := json.Marshal(map[string]any{
		"type":  string(d.Type),
		"value": d.Value,
		"cap":   d.MaxDiscountCents,
		"ship":  d.FreeShipping,
	})
	return string(b)
}
