package layouts

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dukerupert/hiri/internal/domain"
)

type promoBannersKey struct{}

// WithPromoBanners attaches the source of the storefront's offer strip to a
// request. The source is called only when a page renders the storefront
// layout, so API calls and assets never pay for the lookup.
func WithPromoBanners(ctx context.Context, src func() []domain.PromoBanner) context.Context {
	return context.WithValue(ctx, promoBannersKey{}, src)
}

// promoBanners is the offer strip for this request, or nothing when no source
// was attached.
func promoBanners(ctx context.Context) []domain.PromoBanner {
	src, ok := ctx.Value(promoBannersKey{}).(func() []domain.PromoBanner)
	if !ok || src == nil {
		return nil
	}
	return src()
}

type appliedOfferKey struct{}

// AppliedOffer is the code a promo link left in the shopper's browser, once
// checkout's own rules say it would work for them: the strip then says
// "Code X applied." instead of staff's line for that discount.
type AppliedOffer struct {
	Code     string
	Discount domain.Discount
	// Referrer is the first name of the member whose referral code this is;
	// "" for any other code, or a member with no first name on file.
	Referrer string
	// Loc is the merchant's timezone, the one the end date is chosen in.
	Loc *time.Location
}

// WithAppliedOffer attaches the source of the shopper's applied offer, called
// only when a page renders the storefront layout, like WithPromoBanners.
func WithAppliedOffer(ctx context.Context, src func() *AppliedOffer) context.Context {
	return context.WithValue(ctx, appliedOfferKey{}, src)
}

// appliedOffer is this request's applied offer, or nil.
func appliedOffer(ctx context.Context) *AppliedOffer {
	src, ok := ctx.Value(appliedOfferKey{}).(func() *AppliedOffer)
	if !ok || src == nil {
		return nil
	}
	return src()
}

// stripBanners is staff's lines without the one for the applied offer's
// discount, which the applied line stands in for.
func stripBanners(banners []domain.PromoBanner, o *AppliedOffer) []domain.PromoBanner {
	if o == nil {
		return banners
	}
	out := make([]domain.PromoBanner, 0, len(banners))
	for _, b := range banners {
		if b.DiscountID != o.Discount.ID {
			out = append(out, b)
		}
	}
	return out
}

// appliedOfferLine is the ads-launch spec's strip line for a code the shopper
// arrived with, built from the discount so it can't promise what checkout
// won't give:
//
//	Code WELCOME50 applied. Half off your first Daily Grind order, up to $30 off. Ends 12/31.
//	Kagen sent you. Half off your first Daily Grind order, up to $30 off. Code KAGEN-X7 applied.
//	Code BIGBAG applied. 20% off your order of $50 or more.
func appliedOfferLine(o *AppliedOffer) string {
	if o == nil || o.Code == "" {
		return ""
	}
	d := o.Discount
	var amount string
	switch {
	case d.Type == domain.DiscountTypePercentage && d.Value == 50:
		amount = "Half off"
	case d.Type == domain.DiscountTypePercentage:
		amount = fmt.Sprintf("%d%% off", d.Value)
	default:
		amount = dollars(d.Value) + " off"
	}
	var scope string
	switch {
	case d.AppliesTo == domain.DiscountAppliesToSubscriptionSignup:
		scope = "your first Daily Grind order"
	case d.Eligibility == domain.DiscountEligibilitySubscribers:
		// Members already get their Daily Grind; this is one order on top.
		scope = "one extra order"
	default:
		scope = "your order"
	}
	if d.MinimumOrderCents != nil && *d.MinimumOrderCents > 0 {
		scope += " of " + dollars(*d.MinimumOrderCents) + " or more"
	}
	offer := amount + " " + scope
	if d.Type == domain.DiscountTypePercentage && d.MaxDiscountCents != nil {
		offer += ", up to " + dollars(*d.MaxDiscountCents) + " off"
	}
	offer += "."
	if d.ExpiresAt != nil {
		// Stored as the first instant it no longer works: the start of the
		// day after the one staff picked, in merchant time.
		loc := o.Loc
		if loc == nil {
			loc = time.UTC
		}
		offer += " Ends " + d.ExpiresAt.In(loc).Add(-time.Nanosecond).Format("1/2") + "."
	}
	if d.IsReferral {
		who := "A friend"
		if o.Referrer != "" {
			who = o.Referrer
		}
		return who + " sent you. " + offer + " Code " + o.Code + " applied."
	}
	return "Code " + o.Code + " applied. " + offer
}

// dollars is cents as "$30", or "$7.50" when there are cents.
func dollars(cents int) string {
	if cents%100 == 0 {
		return fmt.Sprintf("$%d", cents/100)
	}
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

// promoHasAsterisk reports whether any banner line carries an asterisk, the
// mark that sends shoppers to the offer limits on the terms page.
func promoHasAsterisk(banners []domain.PromoBanner) bool {
	for _, b := range banners {
		if strings.Contains(b.Text, "*") {
			return true
		}
	}
	return false
}

// Preload is one <link rel="preload" as="image">, scoped by media so each
// breakpoint fetches only its own file.
type Preload struct {
	Href  string
	Type  string // e.g. "image/webp"; browsers skip types they can't use
	Media string // e.g. "(max-width: 767px)"
}
