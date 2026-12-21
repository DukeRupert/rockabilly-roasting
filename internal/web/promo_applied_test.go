package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/store/sqlcgen"
	"github.com/dukerupert/hiri/internal/testutil"
	"github.com/dukerupert/hiri/internal/ui/layouts"
)

// The offer strip's "Code X applied." line: only for a code checkout would
// take from this shopper, on the kind of order the code is for.
func TestAppliedOffer(t *testing.T) {
	d := newSubscribeDeps(t)
	ctx := context.Background()

	t.Run("no code, no line", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		offer, err := d.appliedOffer(ctx, tx, nil, "", nil)
		require.NoError(t, err)
		assert.Nil(t, offer)
	})

	t.Run("a welcome code is applied for a newcomer", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		code := grindWelcomeCode(t, tx)
		offer, err := d.appliedOffer(ctx, tx, nil, code, nil)
		require.NoError(t, err)
		require.NotNil(t, offer)
		assert.Equal(t, code, offer.Code)
		assert.Equal(t, 50, offer.Discount.Value)
	})

	t.Run("but not for a member, who can't use it", func(t *testing.T) {
		member := committedMember(t)
		tx := testutil.NewTestTx(t, testPool)
		offer, err := d.appliedOffer(ctx, tx, nil, grindWelcomeCode(t, tx), member)
		require.NoError(t, err)
		assert.Nil(t, offer)
	})

	t.Run("a cart code is applied too; the strip is not only for signups", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(20),
			testutil.WithAppliesTo(domain.DiscountAppliesToOneTime))
		code := testutil.CreateCouponCode(t, tx, disc.ID).Code
		offer, err := d.appliedOffer(ctx, tx, nil, code, nil)
		require.NoError(t, err)
		require.NotNil(t, offer)
	})

	t.Run("a members-only code shows to a signed-out visitor, not to a signed-in non-member", func(t *testing.T) {
		// The member email links it; membership is checked at the pay step.
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(20),
			testutil.WithAppliesTo(domain.DiscountAppliesToOneTime),
			testutil.WithEligibility(domain.DiscountEligibilitySubscribers))
		code := testutil.CreateCouponCode(t, tx, disc.ID).Code

		offer, err := d.appliedOffer(ctx, tx, nil, code, nil)
		require.NoError(t, err)
		require.NotNil(t, offer, "signed out")
		assert.Equal(t, disc.ID, offer.Discount.ID)

		stranger := testutil.CreateCustomer(t, tx)
		offer, err = d.appliedOffer(ctx, tx, nil, code, stranger)
		require.NoError(t, err)
		assert.Nil(t, offer, "signed in, not a member")
	})

	t.Run("a minimum order is left to checkout", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(20),
			testutil.WithAppliesTo(domain.DiscountAppliesToOneTime), testutil.WithMinimumOrder(5000))
		offer, err := d.appliedOffer(ctx, tx, nil, testutil.CreateCouponCode(t, tx, disc.ID).Code, nil)
		require.NoError(t, err)
		assert.NotNil(t, offer)
	})

	t.Run("an unknown, inactive or expired code shows nothing", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		offer, err := d.appliedOffer(ctx, tx, nil, "NOSUCHCODE", nil)
		require.NoError(t, err)
		assert.Nil(t, offer)

		inactive := testutil.CreateDiscount(t, tx, testutil.WithDiscountActive(false))
		offer, err = d.appliedOffer(ctx, tx, nil, testutil.CreateCouponCode(t, tx, inactive.ID).Code, nil)
		require.NoError(t, err)
		assert.Nil(t, offer)

		expired := testutil.CreateDiscount(t, tx, testutil.WithDiscountExpiry(time.Now().Add(-time.Hour)))
		offer, err = d.appliedOffer(ctx, tx, nil, testutil.CreateCouponCode(t, tx, expired.ID).Code, nil)
		require.NoError(t, err)
		assert.Nil(t, offer)
	})

	t.Run("the cart's own code, once checkout has taken the link's", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		cartCode := func(value int, opts ...testutil.DiscountOption) (*uuid.UUID, string) {
			disc := testutil.CreateDiscount(t, tx, append([]testutil.DiscountOption{testutil.WithDiscountValue(value),
				testutil.WithAppliesTo(domain.DiscountAppliesToOneTime)}, opts...)...)
			coupon := testutil.CreateCouponCode(t, tx, disc.ID)
			cart, err := d.CartService.GetOrCreateCart(ctx, tx, nil)
			require.NoError(t, err)
			_, err = d.OrderService.UpdateCartDiscount(ctx, tx, cart.ID, &disc.ID, &coupon.ID)
			require.NoError(t, err)
			return &cart.ID, coupon.Code
		}
		cartID, held := cartCode(15)
		other := testutil.CreateCouponCode(t, tx,
			testutil.CreateDiscount(t, tx, testutil.WithAppliesTo(domain.DiscountAppliesToOneTime)).ID).Code

		offer, err := d.appliedOffer(ctx, tx, cartID, "", nil)
		require.NoError(t, err)
		require.NotNil(t, offer, "no link cookie left, the cart's code still shows")
		assert.Equal(t, held, offer.Code)

		offer, err = d.appliedOffer(ctx, tx, cartID, other, nil)
		require.NoError(t, err)
		require.NotNil(t, offer)
		assert.Equal(t, held, offer.Code, "the cart's code is what checkout charges")

		// A cart code that no longer works falls through to the link's.
		deadCart, _ := cartCode(15, testutil.WithDiscountExpiry(time.Now().Add(-time.Hour)))
		offer, err = d.appliedOffer(ctx, tx, deadCart, other, nil)
		require.NoError(t, err)
		require.NotNil(t, offer)
		assert.Equal(t, other, offer.Code)

		gone := uuid.New()
		offer, err = d.appliedOffer(ctx, tx, &gone, "", nil)
		require.NoError(t, err)
		assert.Nil(t, offer, "a cart cookie for a cart that is gone")
	})

	// cartWithCode is a cart holding code on disc, with qty bags at $18.
	cartWithCode := func(t *testing.T, tx pgx.Tx, disc *domain.Discount, qty int) (uuid.UUID, string) {
		t.Helper()
		coupon := testutil.CreateCouponCode(t, tx, disc.ID)
		cart, err := d.CartService.GetOrCreateCart(ctx, tx, nil)
		require.NoError(t, err)
		if qty > 0 {
			variant := testutil.CreateVariant(t, tx, testutil.CreateProduct(t, tx).ID)
			testutil.SetBasePriceForVariant(t, tx, variant.ID, 1800, "USD")
			_, err = d.CartService.AddItem(ctx, tx, cart.ID, variant.ID, qty)
			require.NoError(t, err)
		}
		_, err = d.OrderService.UpdateCartDiscount(ctx, tx, cart.ID, &disc.ID, &coupon.ID)
		require.NoError(t, err)
		return cart.ID, coupon.Code
	}

	t.Run("a cart with no code: no line from it, and the link's code still shows", func(t *testing.T) {
		// The common case: most shoppers with a cart hold no code.
		tx := testutil.NewTestTx(t, testPool)
		cart, err := d.CartService.GetOrCreateCart(ctx, tx, nil)
		require.NoError(t, err)

		offer, err := d.appliedOffer(ctx, tx, &cart.ID, "", nil)
		require.NoError(t, err)
		assert.Nil(t, offer)

		link := testutil.CreateCouponCode(t, tx,
			testutil.CreateDiscount(t, tx, testutil.WithAppliesTo(domain.DiscountAppliesToOneTime)).ID).Code
		offer, err = d.appliedOffer(ctx, tx, &cart.ID, link, nil)
		require.NoError(t, err)
		require.NotNil(t, offer)
		assert.Equal(t, link, offer.Code)
	})

	t.Run("a cart below its code's minimum is not told the code is applied", func(t *testing.T) {
		// Checkout prices the cart without the discount there, so the strip
		// must not claim it.
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(20),
			testutil.WithAppliesTo(domain.DiscountAppliesToOneTime), testutil.WithMinimumOrder(5000))

		under, _ := cartWithCode(t, tx, disc, 2) // $36
		offer, err := d.appliedOffer(ctx, tx, &under, "", nil)
		require.NoError(t, err)
		assert.Nil(t, offer, "$36 is under the $50 minimum")

		over, code := cartWithCode(t, tx, disc, 3) // $54
		offer, err = d.appliedOffer(ctx, tx, &over, "", nil)
		require.NoError(t, err)
		require.NotNil(t, offer, "$54 meets it")
		assert.Equal(t, code, offer.Code)
	})

	t.Run("who is signed in decides whether the cart's code shows", func(t *testing.T) {
		member := committedMember(t)
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(20),
			testutil.WithAppliesTo(domain.DiscountAppliesToOneTime),
			testutil.WithEligibility(domain.DiscountEligibilitySubscribers))
		cartID, code := cartWithCode(t, tx, disc, 1)

		offer, err := d.appliedOffer(ctx, tx, &cartID, "", member)
		require.NoError(t, err)
		require.NotNil(t, offer, "a signed-in member")
		assert.Equal(t, code, offer.Code)

		offer, err = d.appliedOffer(ctx, tx, &cartID, "", testutil.CreateCustomer(t, tx))
		require.NoError(t, err)
		assert.Nil(t, offer, "signed in, not a member")
	})

	t.Run("a referral code names the member who sent it, and not to themselves", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(50),
			testutil.WithAppliesTo(domain.DiscountAppliesToSubscriptionSignup),
			testutil.WithEligibility(domain.DiscountEligibilityNewSubscribers),
			testutil.WithUsageLimit(domain.CouponUsageOncePerCustomer))
		require.NoError(t, d.DiscountService.SetReferralOffer(ctx, tx, disc.ID, testutil.TestActor()))
		referrer := testutil.CreateCustomer(t, tx, testutil.WithCustomerName("Dana", "Ruiz"))
		coupon := testutil.CreateCouponCode(t, tx, disc.ID, func(p *sqlcgen.CreateCouponCodeParams) {
			p.CustomerID = &referrer.ID
		})

		offer, err := d.appliedOffer(ctx, tx, nil, coupon.Code, nil)
		require.NoError(t, err)
		require.NotNil(t, offer)
		assert.Equal(t, "Dana", offer.Referrer)

		offer, err = d.appliedOffer(ctx, tx, nil, coupon.Code, referrer)
		require.NoError(t, err)
		assert.Nil(t, offer, "a member's own code")
	})
}

// End to end: the cookie a promo link leaves turns the strip's line for that
// discount into the applied line; a wholesale account sees no strip.
func TestPromoStripAppliedFromCookie(t *testing.T) {
	d := newSubscribeDeps(t)
	disc, staffText := promotedDiscount(t, d, testutil.WithDiscountValue(20),
		testutil.WithAppliesTo(domain.DiscountAppliesToOneTime))
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	code := testutil.CreateCouponCode(t, tx, disc.ID).Code
	require.NoError(t, tx.Commit(ctx))

	render := func(customer *domain.Customer, cookie string) string {
		page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, layouts.Storefront(layouts.StorefrontProps{Title: "t"}).Render(r.Context(), w))
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: promoCookieName, Value: cookie})
		}
		if customer != nil {
			r = r.WithContext(auth.WithCustomer(r.Context(), customer))
		}
		w := httptest.NewRecorder()
		d.withPromoBanners(page).ServeHTTP(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	without := render(nil, "")
	assert.Contains(t, without, staffText)
	assert.NotContains(t, without, "data-applied-offer")

	with := render(nil, strings.ToLower(code))
	assert.Contains(t, with, "<li data-applied-offer>Code "+strings.ToUpper(code)+" applied. 20% off your order.</li>",
		"the cookie's code, as checkout stores it")
	assert.NotContains(t, with, staffText, "stands in for staff's line")

	wholesale := &domain.Customer{AccountType: domain.AccountTypeWholesale}
	assert.NotContains(t, render(wholesale, code), `aria-label="Current offers"`)
}
