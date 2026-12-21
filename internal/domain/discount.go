package domain

import (
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// DiscountType represents the kind of discount applied.
type DiscountType string

const (
	DiscountTypePercentage   DiscountType = "percentage"
	DiscountTypeFixedAmount  DiscountType = "fixed_amount"
	DiscountTypeFreeShipping DiscountType = "free_shipping"
)

// CouponUsageLimit says how many times a discount's codes can be redeemed.
type CouponUsageLimit string

const (
	// CouponUsageSingleUse: each code is spent by the first paid order that
	// uses it, whoever placed it.
	CouponUsageSingleUse CouponUsageLimit = "single_use"
	// CouponUsageOncePerCustomer: a code anyone can use, each customer once.
	// The limit is per discount, not per code, so a customer cannot use the
	// same offer twice through two of its codes.
	CouponUsageOncePerCustomer CouponUsageLimit = "once_per_customer"
)

// Valid reports whether l is one of the defined limits.
func (l CouponUsageLimit) Valid() bool {
	return l == CouponUsageSingleUse || l == CouponUsageOncePerCustomer
}

// DiscountEligibility says who may use a discount at all.
type DiscountEligibility string

const (
	DiscountEligibilityAnyone DiscountEligibility = "anyone"
	// DiscountEligibilitySubscribers limits a discount to signed-in customers
	// holding an active subscription (not paused, past due, cancelled or
	// expired), on an order
	// for themselves.
	DiscountEligibilitySubscribers DiscountEligibility = "subscribers"
	// DiscountEligibilityNewSubscribers limits a discount to customers who
	// have never held a subscription, in any status.
	DiscountEligibilityNewSubscribers DiscountEligibility = "new_subscribers"
)

// Valid reports whether e is one of the defined eligibilities.
func (e DiscountEligibility) Valid() bool {
	switch e {
	case DiscountEligibilityAnyone, DiscountEligibilitySubscribers, DiscountEligibilityNewSubscribers:
		return true
	}
	return false
}

// DiscountAppliesTo says which kind of order a discount's code works on.
type DiscountAppliesTo string

const (
	// DiscountAppliesToOneTime: cart checkout. Every code before this setting
	// existed was one of these.
	DiscountAppliesToOneTime DiscountAppliesTo = "one_time"
	// DiscountAppliesToSubscriptionSignup: the first order of a new
	// subscription. Renewals are priced from the plan and never see it.
	DiscountAppliesToSubscriptionSignup DiscountAppliesTo = "subscription_signup"
)

// Valid reports whether a is one of the defined order kinds.
func (a DiscountAppliesTo) Valid() bool {
	return a == DiscountAppliesToOneTime || a == DiscountAppliesToSubscriptionSignup
}

// Discount represents a discount rule.
type Discount struct {
	ID                uuid.UUID
	Name              string
	Description       *string
	Type              DiscountType
	Value             int
	MinimumOrderCents *int
	StartsAt          *time.Time
	ExpiresAt         *time.Time
	Active            bool
	UsageLimit        CouponUsageLimit
	Eligibility       DiscountEligibility
	AppliesTo         DiscountAppliesTo
	// IsReferral marks the one discount members share: each member's own
	// code on it says who referred the friend. See ReferralReward.
	IsReferral bool
	// BannerText is the line staff wrote to promote it in the storefront's
	// offer strip; empty when it is not promoted.
	BannerText string
	// MaxDiscountCents caps what a percentage discount takes off one order;
	// nil means no cap. Fixed amounts never carry one.
	MaxDiscountCents *int
	// FreeShipping waives shipping on the order the code is used on.
	FreeShipping bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// AmountOff is what d takes off an order with this subtotal, in cents: the
// percentage or fixed amount, held to the cap, and never more than the
// subtotal. Every checkout prices a coupon through this, so the cart, the
// signup and the placed order can't disagree about it.
func (d *Discount) AmountOff(subtotalCents int) int {
	var off int
	switch d.Type {
	case DiscountTypePercentage:
		off = subtotalCents * d.Value / 100
	case DiscountTypeFixedAmount:
		off = d.Value
	}
	if d.MaxDiscountCents != nil {
		off = min(off, *d.MaxDiscountCents)
	}
	return max(min(off, subtotalCents), 0)
}

// promoCodePattern is the shape a code may take in a promo link
// (?promo=CODE): codes are stored uppercase, minted referral codes are
// NAME-XXXX, and staff-typed codes may use an underscore. Anything else is
// not carried, so the cookie never holds markup.
var promoCodePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{0,63}$`)

// NormalizePromoCode returns code as checkout stores it, or "" when it cannot
// travel in a promo link.
func NormalizePromoCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if !promoCodePattern.MatchString(code) {
		return ""
	}
	return code
}

// MaxBannerTextLen is the longest banner line staff may write, in characters.
// The column enforces the same limit (migration 098).
const MaxBannerTextLen = 120

// PromoBanner is one line of the storefront's offer strip: staff's copy for a
// live discount, and where it leads.
type PromoBanner struct {
	// DiscountID lets the strip drop this line when the shopper's own code
	// is for the same discount and gets the "Code X applied." line instead.
	DiscountID uuid.UUID
	Text       string
	Href       string
	// CheckoutCode is the code when cart checkout takes it, empty otherwise
	// (a signup code, the referral offer). The checkout page applies it in
	// place when the line is tapped, rather than following Href away from
	// the order the shopper is placing.
	CheckoutCode string
}

// CouponCode represents a redeemable coupon tied to a discount.
type CouponCode struct {
	ID                uuid.UUID
	DiscountID        uuid.UUID
	Code              string
	CustomerID        *uuid.UUID
	RedeemedAt        *time.Time
	RedeemedBy        *uuid.UUID
	RedeemedByOrderID *uuid.UUID
	CreatedAt         time.Time
}

// CouponRedemption is one paid order's use of a once-per-customer discount.
// Single-use codes record their redemption on CouponCode instead.
type CouponRedemption struct {
	ID           uuid.UUID
	DiscountID   uuid.UUID
	CouponCodeID uuid.UUID
	CustomerID   uuid.UUID
	OrderID      uuid.UUID
	RedeemedAt   time.Time
}

// AppliedDiscount represents the result of evaluating a discount against a cart.
type AppliedDiscount struct {
	Discount     *Discount
	CouponCode   *CouponCode
	AmountCents  int
	FreeShipping bool
}

// ReferralRewardStatus is where a member's earned free bag stands.
type ReferralRewardStatus string

const (
	ReferralRewardOwed ReferralRewardStatus = "owed"
	ReferralRewardSent ReferralRewardStatus = "sent"
	// ReferralRewardVoid: the friend's order was cancelled before the bag
	// went out.
	ReferralRewardVoid ReferralRewardStatus = "void"
)

// ReferralReward is a free bag a member earned: one per paid order placed with
// the member's referral code.
type ReferralReward struct {
	ID                 uuid.UUID
	ReferrerCustomerID uuid.UUID
	ReferredCustomerID uuid.UUID
	CouponCodeID       uuid.UUID
	OrderID            uuid.UUID
	Status             ReferralRewardStatus
	SentAt             *time.Time
	SentBy             *uuid.UUID
	CreatedAt          time.Time
}

// ReferralRewardRow is a ReferralReward with what the admin list shows beside
// it: who earned it, the friend's order and the code used.
type ReferralRewardRow struct {
	ReferralReward
	ReferrerEmail     string
	ReferrerFirstName string
	ReferrerLastName  string
	OrderNumber       string
	Code              string
}
