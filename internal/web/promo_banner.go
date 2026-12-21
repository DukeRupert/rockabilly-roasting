package web

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/layouts"
)

// withPromoBanners gives the storefront layout its offer strip: the live
// discounts staff have written banner copy for, filtered to what this shopper
// could use. Lazy and at most once per request, so only a page that renders
// the layout runs the lookup. Best-effort: a failed lookup logs and leaves
// the strip off rather than failing the page.
//
// Must sit inside optionalCustomerSession, which puts the shopper in context.
func (d *Deps) withPromoBanners(next http.Handler) http.Handler {
	if d.DiscountService == nil || d.Pool == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		customer, _ := auth.CustomerFromContext(ctx)
		load := sync.OnceValue(func() []domain.PromoBanner {
			var banners []domain.PromoBanner
			err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
				var txErr error
				banners, txErr = d.DiscountService.StorefrontBanners(ctx, tx, customer)
				return txErr
			})
			if err != nil {
				logging.FromContext(ctx).Warn("storefront promo banners", "error", err)
				return nil
			}
			return banners
		})
		applied := sync.OnceValue(func() *layouts.AppliedOffer {
			if customer != nil && customer.AccountType == domain.AccountTypeWholesale {
				return nil // wholesale gets no strip at all
			}
			var offer *layouts.AppliedOffer
			err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
				var txErr error
				offer, txErr = d.appliedOffer(ctx, tx, getCartID(r), pendingPromo(r), customer)
				return txErr
			})
			if err != nil {
				logging.FromContext(ctx).WarnContext(ctx, "storefront applied offer", "error", err)
				return nil
			}
			return offer
		})
		ctx = layouts.WithPromoBanners(ctx, load)
		ctx = layouts.WithAppliedOffer(ctx, applied)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// appliedOffer is the strip's "Code X applied." line. The cart's own code
// comes first: once checkout takes a link's code it forgets the link (and a
// cart code is what checkout charges), so without it the strip would go back
// to inviting the shopper to use a code they already have. Otherwise the
// code a promo link left, when checkout would take it from this shopper:
// checked against
// every rule checkout uses, on the kind of order the code is for. nil for no
// code, or one checkout refuses. A members-only code still shows to a
// signed-out visitor: the member email links it, and membership is checked at
// the pay step (the spec's rule). A link's code is not held to its minimum
// order, which depends on a cart the visitor hasn't filled yet; the line
// states the minimum instead.
func (d *Deps) appliedOffer(ctx context.Context, tx pgx.Tx, cartID *uuid.UUID, code string, customer *domain.Customer) (*layouts.AppliedOffer, error) {
	if d.CheckoutService == nil {
		return nil, nil
	}
	if offer, err := d.cartOffer(ctx, tx, cartID, customer); offer != nil || err != nil {
		return offer, err
	}
	if code == "" {
		return nil, nil
	}
	found, _, err := d.CheckoutService.CouponDiscount(ctx, tx, code)
	if err != nil || found == nil {
		return nil, err
	}
	use := app.CouponUse{SubscriptionSignup: found.AppliesTo == domain.DiscountAppliesToSubscriptionSignup}
	if customer != nil {
		use.CustomerID = &customer.ID
		use.SignedInCustomerID = &customer.ID
	}
	discount, coupon, err := d.CheckoutService.ApplyCoupon(ctx, tx, code, math.MaxInt32, use)
	switch {
	case errors.Is(err, app.ErrCouponSignInRequired):
		// Every rule before the sign-in check passed; the rest wait for the
		// pay step, where the member signs in.
		discount = found
	case isCouponRefusal(err):
		return nil, nil
	case err != nil:
		return nil, err
	}
	offer := &layouts.AppliedOffer{Code: code, Discount: *discount, Loc: d.MerchantTZ}
	// A referral code never asks for sign-in, so coupon is set here.
	if discount.IsReferral && coupon != nil && coupon.CustomerID != nil && d.CustomerService != nil {
		if referrer, err := d.CustomerService.GetCustomer(ctx, tx, *coupon.CustomerID); err == nil {
			offer.Referrer = strings.TrimSpace(referrer.FirstName)
		}
	}
	return offer, nil
}

// cartOffer is the code applied to the shopper's cart, if checkout would
// still take it: the same check the checkout page makes on load, against the
// same subtotal, so a cart below the code's minimum order is not told the
// code is applied while checkout takes nothing off. nil for no cart, no code,
// or one that does not work on this cart.
func (d *Deps) cartOffer(ctx context.Context, tx pgx.Tx, cartID *uuid.UUID, customer *domain.Customer) (*layouts.AppliedOffer, error) {
	if cartID == nil || d.CartService == nil {
		return nil, nil
	}
	cart, err := d.CartService.GetCart(ctx, tx, *cartID)
	if errors.Is(err, app.ErrCartNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if cart.AppliedCouponCodeID == nil {
		return nil, nil
	}
	items, err := d.CartService.ListItems(ctx, tx, cart.ID)
	if err != nil {
		return nil, err
	}
	subtotal := 0
	for _, it := range items {
		subtotal += it.UnitPrice * it.Quantity
	}
	var use app.CouponUse
	if customer != nil {
		use.CustomerID = &customer.ID
		use.SignedInCustomerID = &customer.ID
	}
	discount, coupon, err := d.CheckoutService.CheckAppliedCoupon(ctx, tx, *cart.AppliedCouponCodeID, subtotal, use)
	switch {
	case isCouponRefusal(err):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return &layouts.AppliedOffer{Code: coupon.Code, Discount: *discount, Loc: d.MerchantTZ}, nil
}

// linkOfferApplies reports whether a promo link's code would show as applied
// in the offer strip for the shopper in the session: the same rule, cart
// included, so GA4's offer_applied and the strip never disagree. A cart that
// already holds another working code keeps it (checkout never offers the
// link's), so the link's code is not reported then. Best-effort: a failed lookup
// reports nothing, as an event lost beats one that is wrong.
func (d *Deps) linkOfferApplies(r *http.Request, code string) bool {
	if d.Pool == nil {
		return false
	}
	ctx := r.Context()
	customer, _ := auth.CustomerFromContext(ctx)
	if customer != nil && customer.AccountType == domain.AccountTypeWholesale {
		return false
	}
	var offer *layouts.AppliedOffer
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		offer, txErr = d.appliedOffer(ctx, tx, getCartID(r), code, customer)
		return txErr
	})
	if err != nil {
		logging.FromContext(ctx).WarnContext(ctx, "promo link: offer check", "error", err)
		return false
	}
	return offer != nil && strings.EqualFold(offer.Code, code)
}
