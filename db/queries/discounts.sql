-- name: CreateDiscount :one
INSERT INTO discounts (id, name, description, type, value, minimum_order_cents, starts_at, expires_at, active, usage_limit, eligibility, applies_to, max_discount_cents, free_shipping)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: GetDiscountByID :one
SELECT * FROM discounts WHERE id = $1;

-- name: UpdateDiscount :one
UPDATE discounts
SET name = $2, description = $3, type = $4, value = $5, minimum_order_cents = $6,
    starts_at = $7, expires_at = $8, active = $9, eligibility = $10, applies_to = $11,
    max_discount_cents = $12, free_shipping = $13, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: SetDiscountActive :one
-- Only the flag: activating or deactivating must leave every rule alone.
UPDATE discounts SET active = $2, updated_at = now() WHERE id = $1
RETURNING *;

-- name: DeleteDiscount :exec
DELETE FROM discounts WHERE id = $1;

-- name: CreateCouponCode :one
INSERT INTO coupon_codes (id, discount_id, code, customer_id)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetCouponCodeByCode :one
-- Case-insensitive: codes are stored uppercase by the admin form, but legacy
-- or hand-inserted rows may differ and customers type in any case.
SELECT * FROM coupon_codes WHERE UPPER(code) = UPPER($1);

-- name: GetCouponCodeByID :one
SELECT * FROM coupon_codes WHERE id = $1;

-- name: ListCouponCodesByDiscount :many
SELECT * FROM coupon_codes
WHERE discount_id = $1
ORDER BY created_at DESC;

-- name: MarkCouponCodeRedeemed :exec
UPDATE coupon_codes
SET redeemed_at = now(), redeemed_by = $2
WHERE id = $1;

-- name: RedeemCouponCode :one
-- Atomically redeem a coupon — only succeeds if redeemed_at IS NULL.
-- Returns the row if successful; pgx.ErrNoRows if already redeemed.
UPDATE coupon_codes
SET redeemed_at = now(),
    redeemed_by = $2,
    redeemed_by_order_id = $3
WHERE id = $1
  AND redeemed_at IS NULL
RETURNING *;

-- name: DeleteCouponCode :exec
DELETE FROM coupon_codes WHERE id = $1;

-- name: ReleaseCouponCodeByOrderID :exec
-- Reverses a coupon redemption tied to a specific order. Used when an order
-- is cancelled (admin or abandoned-checkout cleanup) so the code can be used
-- again. No-op if the coupon was never redeemed for that order.
UPDATE coupon_codes
SET redeemed_at = NULL,
    redeemed_by = NULL,
    redeemed_by_order_id = NULL
WHERE redeemed_by_order_id = $1;

-- name: GetCouponCodeByOrderID :one
SELECT * FROM coupon_codes
WHERE redeemed_by_order_id = $1;

-- name: CreateCouponRedemption :one
-- Records a once-per-customer redemption. Either unique key can refuse it:
-- this customer already used the discount on another order, or this order
-- already holds its row from an earlier pass through capture. Both come back
-- as no row; GetCouponRedemptionByOrderID tells them apart.
INSERT INTO coupon_redemptions (discount_id, coupon_code_id, customer_id, order_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetCouponRedemptionByOrderID :one
SELECT * FROM coupon_redemptions WHERE order_id = $1;

-- name: CustomerHasRedeemedDiscount :one
SELECT EXISTS (
    SELECT 1 FROM coupon_redemptions
    WHERE discount_id = $1 AND customer_id = $2
);

-- name: DeleteCouponRedemptionByOrderID :exec
-- The once-per-customer half of releasing a cancelled order's coupon.
DELETE FROM coupon_redemptions WHERE order_id = $1;

-- name: CountCouponRedemptionsByDiscount :one
SELECT count(*) FROM coupon_redemptions WHERE discount_id = $1;

-- name: ListCouponRedemptionsByDiscount :many
SELECT * FROM coupon_redemptions
WHERE discount_id = $1
ORDER BY redeemed_at DESC
LIMIT $2;

-- name: CustomerIsSubscriber :one
-- Whether a customer counts as a member for a subscribers-only discount: they
-- hold an active subscription. Paused and past-due subscriptions do not count;
-- the client's offer is for active members only.
SELECT EXISTS (
    SELECT 1 FROM subscriptions
    WHERE customer_id = $1
      AND status = 'active'
);

-- name: CustomerHasEverSubscribed :one
-- Whether a customer has held a subscription in any status, for a
-- new-subscribers-only discount.
SELECT EXISTS (
    SELECT 1 FROM subscriptions WHERE customer_id = $1
);

-- name: GetReferralDiscount :one
SELECT * FROM discounts WHERE is_referral;

-- name: MarkReferralDiscount :exec
-- Marks one discount the referral offer. Run after ClearReferralDiscount in the
-- same transaction: the one-offer index is a partial unique index, checked row
-- by row and not deferrable, so a single UPDATE that unmarks one row and marks
-- another fails whenever it reaches the new row first.
UPDATE discounts SET is_referral = true, updated_at = now() WHERE id = $1;

-- name: ClearReferralDiscount :exec
UPDATE discounts SET is_referral = false, updated_at = now() WHERE is_referral;

-- name: GetMemberCouponCode :one
SELECT * FROM coupon_codes
WHERE discount_id = $1 AND customer_id = $2
ORDER BY created_at
LIMIT 1;

-- name: CreateReferralReward :one
-- One per paid order; a capture that runs twice finds its own row.
INSERT INTO referral_rewards (referrer_customer_id, referred_customer_id, coupon_code_id, order_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (order_id) DO NOTHING
RETURNING *;

-- name: VoidReferralRewardByOrderID :exec
-- A cancelled order takes back the bag it earned, unless it already went out.
UPDATE referral_rewards SET status = 'void'
WHERE order_id = $1 AND status = 'owed';

-- name: MarkReferralRewardSent :one
UPDATE referral_rewards
SET status = 'sent', sent_at = now(), sent_by = $2
WHERE id = $1 AND status = 'owed'
RETURNING *;

-- name: ListReferralRewardsByStatus :many
SELECT rr.*,
       referrer.email      AS referrer_email,
       referrer.first_name AS referrer_first_name,
       referrer.last_name  AS referrer_last_name,
       o.number            AS order_number,
       cc.code             AS code
FROM referral_rewards rr
JOIN customers referrer ON referrer.id = rr.referrer_customer_id
JOIN orders o           ON o.id = rr.order_id
JOIN coupon_codes cc    ON cc.id = rr.coupon_code_id
WHERE rr.status = $1
ORDER BY rr.created_at
LIMIT $2;

-- name: CountReferralRewardsByReferrer :one
SELECT count(*) FROM referral_rewards
WHERE referrer_customer_id = $1 AND status <> 'void';

-- name: SetDiscountBannerText :exec
UPDATE discounts SET banner_text = $2, updated_at = now() WHERE id = $1;

-- name: ListBannerDiscounts :many
-- The live discounts with banner copy, soonest to end first: the offer about
-- to run out is the one worth a shopper's attention. promo_code is the code
-- the banner link carries: the discount's one shared, unspent code, or empty
-- when there is none or more than one and the link could not pick.
SELECT sqlc.embed(discounts),
       COALESCE((SELECT min(c.code) FROM coupon_codes c
                 WHERE c.discount_id = discounts.id
                   AND c.customer_id IS NULL AND c.redeemed_at IS NULL
                 HAVING count(*) = 1), '')::text AS promo_code
FROM discounts
WHERE active AND banner_text <> ''
  AND (starts_at IS NULL OR starts_at <= now())
  AND (expires_at IS NULL OR expires_at > now())
ORDER BY expires_at ASC NULLS LAST, created_at;
