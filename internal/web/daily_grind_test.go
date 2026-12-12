package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/store/sqlcgen"
	"github.com/dukerupert/hiri/internal/testutil"
)

// The Daily Grind hero's offer line: shown only for a code that would work
// on a signup right now, for this visitor, priced the way the signup prices
// it (against the member price).

func grindRequest(code string, customer *domain.Customer) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
	if code != "" {
		r.AddCookie(&http.Cookie{Name: promoCookieName, Value: code})
	}
	if customer != nil {
		r = r.WithContext(auth.WithCustomer(r.Context(), customer))
	}
	return r
}

func grindWelcomeCode(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	d := testutil.CreateDiscount(t, tx,
		testutil.WithDiscountValue(50),
		testutil.WithMaxDiscount(3000),
		testutil.WithFreeShipping(),
		testutil.WithAppliesTo(domain.DiscountAppliesToSubscriptionSignup),
		testutil.WithEligibility(domain.DiscountEligibilityNewSubscribers),
		testutil.WithUsageLimit(domain.CouponUsageOncePerCustomer))
	return testutil.CreateCouponCode(t, tx, d.ID).Code
}

func TestGrindOffer(t *testing.T) {
	d := newSubscribeDeps(t)
	ctx := context.Background()

	t.Run("no code, no offer", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		assert.Nil(t, d.grindOffer(ctx, tx, grindRequest("", nil), 1620))
	})

	t.Run("a welcome code prices the first bag off the member price", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		code := grindWelcomeCode(t, tx)
		offer := d.grindOffer(ctx, tx, grindRequest(code, nil), 1620)
		require.NotNil(t, offer)
		assert.False(t, offer.Referral)
		assert.Equal(t, 810, 1620-offer.Discount.AmountOff(1620), "half of $16.20, not of $18.00")
		assert.True(t, offer.Discount.FreeShipping)
	})

	t.Run("a cart code like GIFT20 is not a Daily Grind offer", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(20),
			testutil.WithAppliesTo(domain.DiscountAppliesToOneTime))
		code := testutil.CreateCouponCode(t, tx, disc.ID).Code
		assert.Nil(t, d.grindOffer(ctx, tx, grindRequest(code, nil), 1620))
	})

	t.Run("an unknown or expired code shows nothing", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		assert.Nil(t, d.grindOffer(ctx, tx, grindRequest("NOSUCHCODE", nil), 1620))
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(50),
			testutil.WithAppliesTo(domain.DiscountAppliesToSubscriptionSignup),
			testutil.WithDiscountActive(false))
		code := testutil.CreateCouponCode(t, tx, disc.ID).Code
		assert.Nil(t, d.grindOffer(ctx, tx, grindRequest(code, nil), 1620))
	})

	t.Run("a signed-in member can't use a new-subscriber code, so sees no offer", func(t *testing.T) {
		member := committedMember(t)
		tx := testutil.NewTestTx(t, testPool)
		code := grindWelcomeCode(t, tx)
		assert.Nil(t, d.grindOffer(ctx, tx, grindRequest(code, member), 1620))
	})

	t.Run("a wholesale account sees no retail offer", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		code := grindWelcomeCode(t, tx)
		wholesale := &domain.Customer{AccountType: domain.AccountTypeWholesale}
		assert.Nil(t, d.grindOffer(ctx, tx, grindRequest(code, wholesale), 1620))
	})

	t.Run("a referral code names the member who sent it", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		disc := testutil.CreateDiscount(t, tx, testutil.WithDiscountValue(50),
			testutil.WithAppliesTo(domain.DiscountAppliesToSubscriptionSignup),
			testutil.WithEligibility(domain.DiscountEligibilityNewSubscribers),
			testutil.WithUsageLimit(domain.CouponUsageOncePerCustomer))
		require.NoError(t, d.DiscountService.SetReferralOffer(ctx, tx, disc.ID, testutil.TestActor()))
		referrer := testutil.CreateCustomer(t, tx, testutil.WithCustomerName("Dana", "Ruiz"))
		// A member's own code on the referral offer, as MemberReferralCode
		// mints it for a current member.
		coupon := testutil.CreateCouponCode(t, tx, disc.ID, func(p *sqlcgen.CreateCouponCodeParams) {
			p.CustomerID = &referrer.ID
		})

		offer := d.grindOffer(ctx, tx, grindRequest(coupon.Code, nil), 1620)
		require.NotNil(t, offer)
		assert.True(t, offer.Referral)
		assert.Equal(t, "Dana", offer.Referrer)

		// The member's own code, used by the member: refused, so no offer.
		assert.Nil(t, d.grindOffer(ctx, tx, grindRequest(coupon.Code, referrer), 1620))
	})
}

func TestBagSizeHelpers(t *testing.T) {
	assert.Equal(t, "3lb", normalizeBagSize("3 lb"))
	assert.Equal(t, "5lb", normalizeBagSize("5LBS"))
	assert.Equal(t, "12oz", normalizeBagSize("12oz"))
	assert.Equal(t, 1620, discountedPrice(1800, 10))
}

func TestSubscriptionsPageVariesOnHXRequest(t *testing.T) {
	d := newSubscribeDeps(t)
	// The page reads coffee attributes for every subscribable product. Other
	// tests in this package commit products, so the handler reaches this
	// whether or not this test made any.
	d.AttributeService = app.NewAttributeService(store.NewAttributeStore(), audit.NewAuditWriter(), metrics.NewRegistry())
	for _, hx := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/subscriptions", nil)
		if hx {
			r.Header.Set("HX-Request", "true")
		}
		w := httptest.NewRecorder()
		d.handleSubscriptionsPage(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Header().Values("Vary"), "HX-Request", "hx=%v", hx)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"), "hx=%v", hx)
		assert.Contains(t, w.Body.String(), "<div data-hide-promo-strip hidden>", "hx=%v", hx)
	}
}
