package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

// grindReferenceSlug is the coffee the Daily Grind page's cost table quotes
// (Chop Top, the first starter card). Its 12oz, 3 lb and 5 lb prices stand
// for "a bag". If it is off sale or unpriced, the first priced card in
// listing order stands in.
const grindReferenceSlug = "chop-top"

// grindCosts reads the cost table's figures from the catalog, the plans and
// the shipping settings. A missing piece leaves its row or sentence off; it
// never fails the page.
func (d *Deps) grindCosts(ctx context.Context, tx pgx.Tx, cards []storefront.SubscriptionProductCard, discountPct int) storefront.GrindCosts {
	costs := storefront.GrindCosts{DiscountPct: discountPct}
	log := logging.FromContext(ctx)

	var ref *storefront.SubscriptionProductCard
	for i := range cards {
		if cards[i].BasePrice == nil {
			continue
		}
		if cards[i].Product.Slug == grindReferenceSlug {
			ref = &cards[i]
			break
		}
		if ref == nil {
			ref = &cards[i]
		}
	}
	if ref != nil {
		costs.BagCents = *ref.BasePrice
		sizes, err := d.sizePrices(ctx, tx, ref.Product.ID)
		if err != nil {
			log.WarnContext(ctx, "daily grind: bag size prices", "error", err)
		}
		costs.Size3lb = sizes["3lb"]
		costs.Size5lb = sizes["5lb"]
	}

	cfg, err := d.CheckoutService.GetShippingConfig(ctx, tx)
	if err != nil {
		log.WarnContext(ctx, "daily grind: shipping config", "error", err)
		costs.Shipping = storefront.GrindShippingLine(false, 0, nil)
	} else {
		costs.Shipping = storefront.GrindShippingLine(true, cfg.FlatRateCents, cfg.FreeShippingThreshold)
	}
	return costs
}

// sizePrices is each bag size's one-off price for a product ("3lb" →
// 6480), from its first priced retail variant in that size. Grinds share a
// price, so the first one stands for the size.
func (d *Deps) sizePrices(ctx context.Context, tx pgx.Tx, productID uuid.UUID) (map[string]int, error) {
	variants, err := d.CatalogService.ListActiveVariantsForChannel(ctx, tx, productID, domain.ChannelRetail)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, v := range variants {
		labels, err := d.CatalogService.VariantOptionLabels(ctx, tx, v.ID)
		if err != nil {
			return out, err
		}
		size := normalizeBagSize(bagSizeLabel(labels))
		if size == "" {
			continue
		}
		if _, seen := out[size]; seen {
			continue
		}
		price, err := d.PricingService.GetBasePrice(ctx, tx, v.ID, "USD")
		if errors.Is(err, app.ErrPriceNotFound) {
			continue
		}
		if err != nil {
			return out, err
		}
		out[size] = price.Amount
	}
	return out, nil
}

// normalizeBagSize folds "3 lb", "3LB" and "3lbs" to "3lb".
func normalizeBagSize(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, " ", ""))
	return strings.TrimSuffix(s, "s")
}

// grindOffer is the code the visitor arrived with, if it would work on a
// Daily Grind signup right now: a welcome, referral or cold code, checked
// against every rule checkout uses, priced against the member price of the
// first bag. Anything else (no code, a cart code like GIFT20, a code this
// shopper can't use) is nil, and the page shows no offer line.
func (d *Deps) grindOffer(ctx context.Context, tx pgx.Tx, r *http.Request, memberCents int) *storefront.GrindOffer {
	code := pendingPromo(r)
	if code == "" || memberCents <= 0 {
		return nil
	}
	use := app.CouponUse{SubscriptionSignup: true}
	if c, ok := auth.CustomerFromContext(r.Context()); ok && c != nil {
		if c.AccountType == domain.AccountTypeWholesale {
			return nil
		}
		use.CustomerID = &c.ID
		use.SignedInCustomerID = &c.ID
	}
	discount, coupon, err := d.CheckoutService.ApplyCoupon(ctx, tx, code, memberCents, use)
	if err != nil {
		// A refused code is the normal case for most visitors; only a lookup
		// that failed outright is worth a log line.
		if !isCouponRefusal(err) {
			logging.FromContext(ctx).WarnContext(ctx, "daily grind: offer lookup", "error", err)
		}
		return nil
	}
	offer := &storefront.GrindOffer{Discount: discount, Referral: discount.IsReferral}
	if discount.IsReferral && coupon.CustomerID != nil {
		if referrer, err := d.CustomerService.GetCustomer(ctx, tx, *coupon.CustomerID); err == nil {
			offer.Referrer = strings.TrimSpace(referrer.FirstName)
		}
	}
	return offer
}

// isCouponRefusal reports whether err is checkout saying no to the code, as
// opposed to failing to look it up.
func isCouponRefusal(err error) bool {
	for _, refusal := range []error{
		app.ErrCouponNotFound, app.ErrCouponAlreadyUsed, app.ErrDiscountNotFound,
		app.ErrDiscountNotActive, app.ErrCouponOwnCode, app.ErrCouponSignupOnly,
		app.ErrCouponOneTimeOnly, app.ErrDiscountNotStarted, app.ErrDiscountExpired,
		app.ErrMinimumOrderNotMet, app.ErrCouponNewSubscribersOnly, app.ErrCouponUsedByCustomer,
		app.ErrCouponSignInRequired, app.ErrCouponSubscribersOnly,
	} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// discountedPrice is a plan's price for a bag, the way order pricing takes
// the plan discount off (see CheckoutService.PriceLines).
func discountedPrice(cents, pct int) int { return cents - cents*pct/100 }
