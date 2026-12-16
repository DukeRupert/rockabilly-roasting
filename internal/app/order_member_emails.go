package app

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/emailtemplates"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/store"
)

// The ads-launch spec's member emails: the referral and next-bag lines in a
// new member's order confirmation, and the "Your coffee's here" email after
// their first order arrives. Both sign off as Kagen.

// FirstDeliveryFallback is how long after shipping the first-delivery email
// goes when no delivery is reported first (the spec's five days; the
// auto-deliver sweep only marks a parcel delivered after seven).
const FirstDeliveryFallback = 5 * 24 * time.Hour

// WithReferrals attaches the discount service the confirmation email reads a
// new member's referral code from. Optional: without it the email leaves the
// referral block out.
func (s *OrderService) WithReferrals(discounts *DiscountService) *OrderService {
	s.referrals = discounts
	return s
}

// accountSubscriptionsURL is where skip, swap and pause live.
func (s *OrderService) accountSubscriptionsURL() string {
	return s.email.BaseURL + "/account/subscriptions"
}

// coffeeTitles are the distinct product titles on the order, in line order.
func (s *OrderService) coffeeTitles(ctx context.Context, tx pgx.Tx, lines []domain.LineItem) []string {
	var titles []string
	seen := map[string]bool{}
	for _, li := range lines {
		v, err := s.catalog.GetVariantByID(ctx, tx, li.VariantID)
		if err != nil {
			continue
		}
		p, err := s.catalog.GetProductByID(ctx, tx, v.ProductID)
		if err != nil || seen[p.Title] {
			continue
		}
		seen[p.Title] = true
		titles = append(titles, p.Title)
	}
	return titles
}

// joinAnd is "A", "A and B", or "A, B and C".
func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// joinOr is "A", "A or B", or "A, B or C".
func joinOr(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// nextBags is a signup order's renewal schedule: each date its new
// subscriptions renew on, with what renewal will charge for the coffee that
// day. priceOf is a subscription's renewal price (see renewalPrice); a
// variant can sit on two plans in one signup, so the price is per
// subscription, never per variant.
func nextBags(subs []domain.Subscription, priceOf func(domain.Subscription) int) []emailtemplates.NextBagData {
	byDay := map[time.Time]int{}
	for _, sub := range subs {
		byDay[sub.NextOrderAt] += priceOf(sub)
	}
	out := make([]emailtemplates.NextBagData, 0, len(byDay))
	for on, amount := range byDay {
		out = append(out, emailtemplates.NextBagData{On: on, Amount: amount})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].On.Before(out[j].On) })
	return out
}

// renewalPrice is what renewal charges for a subscription's coffee: the
// variant's base price less the plan's discount, times the quantity (the
// same planUnitPrice renewal and the heads-up use).
func (s *OrderService) renewalPrice(ctx context.Context, tx pgx.Tx, sub domain.Subscription) (int, error) {
	plan, err := s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
	if err != nil {
		return 0, fmt.Errorf("get plan %s: %w", sub.PlanID, err)
	}
	price, err := s.pricing.GetBasePrice(ctx, tx, sub.VariantID, "USD")
	if err != nil {
		return 0, fmt.Errorf("get price for %s: %w", sub.VariantID, err)
	}
	return planUnitPrice(price.Amount, plan.DiscountPct) * sub.Quantity, nil
}

// ReferralOfferLabel is what a friend gets from a member's referral code, in
// the words the account card, the confirmation page and the confirmation
// email all use: "50% off (up to $30) and free shipping", "$5 off".
func ReferralOfferLabel(d *domain.Discount) string {
	dollars := func(cents int) string {
		if cents%100 == 0 {
			return fmt.Sprintf("$%d", cents/100)
		}
		return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
	}
	var label string
	if d.Type == domain.DiscountTypeFixedAmount {
		label = dollars(d.Value) + " off"
	} else {
		label = fmt.Sprintf("%d%% off", d.Value)
		if d.MaxDiscountCents != nil {
			label += " (up to " + dollars(*d.MaxDiscountCents) + ")"
		}
	}
	if d.FreeShipping {
		label += " and free shipping"
	}
	return label
}

// memberConfirmationExtras fills the retail-only parts of an order
// confirmation. Best-effort past the basics: a referral lookup that fails
// leaves the block out rather than failing the confirmation.
func (s *OrderService) memberConfirmationExtras(ctx context.Context, tx pgx.Tx, order *domain.Order, customer *domain.Customer, lines []domain.LineItem, data *emailtemplates.OrderConfirmData) error {
	data.Retail = order.Channel != domain.OrderChannelWholesale
	if !data.Retail {
		return nil
	}
	data.Pickup = order.ShippingMethod == domain.ShippingMethodPickup
	data.Coffees = joinAnd(s.coffeeTitles(ctx, tx, lines))
	if data.Coffees == "" {
		data.Coffees = "coffee"
	}
	data.AccountURL = s.accountSubscriptionsURL()
	if !IsSubscriptionSignupOrder(order.Metadata) || s.subscriptions == nil {
		return nil
	}
	subs, err := s.subscriptions.ListByOrder(ctx, tx, order.ID)
	if err != nil {
		return fmt.Errorf("list signup subscriptions: %w", err)
	}
	if s.pricing != nil {
		var priceErr error
		data.NextBags = nextBags(subs, func(sub domain.Subscription) int {
			p, err := s.renewalPrice(ctx, tx, sub)
			if err != nil && priceErr == nil {
				priceErr = err
			}
			return p
		})
		if priceErr != nil {
			return priceErr
		}
	}
	if s.referrals == nil {
		return nil
	}
	code, offer, err := s.referrals.MemberReferralCode(ctx, tx, customer)
	if err != nil || code == nil {
		return nil //nolint:nilerr // the referral block is optional
	}
	data.ReferralLink = s.email.BaseURL + "/subscriptions?promo=" + code.Code
	data.ReferralOffer = ReferralOfferLabel(offer)
	return nil
}

// queueFirstDelivery schedules the first-delivery email for a new member's
// signup order, delay from now. Every other order is left alone.
func (s *OrderService) queueFirstDelivery(ctx context.Context, tx pgx.Tx, order *domain.Order, delay time.Duration) error {
	if s.enqueuer == nil || order.CustomerID == nil || !IsSubscriptionSignupOrder(order.Metadata) {
		return nil
	}
	if err := s.enqueuer.EnqueueFirstDelivery(ctx, tx, order.ID, *order.CustomerID, time.Now().Add(delay)); err != nil {
		return fmt.Errorf("enqueue first delivery email: %w", err)
	}
	return nil
}

// firstDeliverySendable: the order went out and wasn't cancelled since.
func firstDeliverySendable(o *domain.Order) bool {
	if o.Closed() {
		return false
	}
	switch o.FulfillmentStatus {
	case domain.FulfillmentStatusShipped, domain.FulfillmentStatusPartiallyShipped,
		domain.FulfillmentStatusDelivered, domain.FulfillmentStatusPartiallyDelivered:
		return true
	}
	return false
}

// brewLines are the spec's "[COFFEE] is best as [BREW METHODS]." lines, one
// per coffee with brew methods set.
func (s *OrderService) brewLines(ctx context.Context, tx pgx.Tx, lines []domain.LineItem) []string {
	var out []string
	seen := map[uuid.UUID]bool{}
	for _, li := range lines {
		v, err := s.catalog.GetVariantByID(ctx, tx, li.VariantID)
		if err != nil || seen[v.ProductID] {
			continue
		}
		seen[v.ProductID] = true
		p, err := s.catalog.GetProductByID(ctx, tx, v.ProductID)
		if err != nil {
			continue
		}
		vals, err := s.attributes.ListProductAttributeValues(ctx, tx, v.ProductID)
		if err != nil {
			continue
		}
		for _, val := range vals {
			if val.KeySlug != "brew-methods" || len(val.Values) == 0 {
				continue
			}
			methods := make([]string, len(val.Values))
			for i, m := range val.Values {
				methods[i] = brewMethodPhrase(m)
			}
			out = append(out, p.Title+" is best as "+joinOr(methods)+".")
		}
	}
	return out
}

// brewMethodPhrase is a brew-method slug in running text: "pour-over".
func brewMethodPhrase(slug string) string {
	switch strings.ToLower(slug) {
	case "pour-over":
		return "pour-over"
	case "french-press":
		return "French press"
	case "cold-brew":
		return "cold brew"
	}
	return strings.ReplaceAll(strings.ToLower(slug), "-", " ")
}

// SendFirstDeliveryEmail sends "Your coffee's here" once for a new member's
// signup order. Two jobs ask for it (on delivery, and FirstDeliveryFallback
// after shipping); the first to claim the order's mark sends, and a failed
// send gives the mark back so River's retry can try again.
func (s *OrderService) SendFirstDeliveryEmail(ctx context.Context, pool *pgxpool.Pool, orderID, customerID uuid.UUID) error {
	var (
		claimed  bool
		order    *domain.Order
		customer *domain.Customer
		brews    []string
	)
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		o, err := s.orders.GetOrderByIDAsStaff(ctx, tx, orderID)
		if err != nil {
			return fmt.Errorf("get order %s: %w", orderID, err)
		}
		if !firstDeliverySendable(o) {
			return nil
		}
		// "Sent when the first order is delivered": a returning member's
		// signup order gets none. The order is pre-created when the payment
		// starts, before its own subscriptions exist, so any subscription
		// older than placed_at belongs to an earlier signup.
		if s.subscriptions != nil {
			returning, err := s.subscriptions.HadSubscriptionBefore(ctx, tx, customerID, o.PlacedAt)
			if err != nil {
				return err
			}
			if returning {
				return nil
			}
		}
		order = o
		c, err := s.customers.GetByID(ctx, tx, customerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", customerID, err)
		}
		customer = c
		lines, err := s.orders.ListLineItems(ctx, tx, o.ID)
		if err != nil {
			return fmt.Errorf("list line items: %w", err)
		}
		brews = s.brewLines(ctx, tx, lines)
		claimed, err = s.orders.ClaimFirstDeliveryEmail(ctx, tx, o.ID)
		return err
	}); err != nil {
		return err
	}
	if !claimed {
		return nil
	}

	release := func() {
		_ = store.Tx(ctx, pool, func(tx pgx.Tx) error {
			return s.orders.ReleaseFirstDeliveryEmail(ctx, tx, order.ID)
		})
	}
	html, text, err := s.email.Renderer.Render("first_delivery", emailtemplates.FirstDeliveryData{
		CustomerName: customer.FirstName,
		Brews:        brews,
		AccountURL:   s.accountSubscriptionsURL(),
		StoreName:    s.email.StoreName,
		StoreURL:     s.email.BaseURL,
	})
	if err != nil {
		release()
		s.metrics.EmailsSent.WithLabelValues("first_delivery", "failed").Inc()
		return fmt.Errorf("render first delivery email: %w", err)
	}
	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: "Your coffee's here. Open the bag.",
		HTML:    html,
		Text:    text,
		Tag:     "first-delivery",
	}); err != nil {
		release()
		s.metrics.EmailsSent.WithLabelValues("first_delivery", "failed").Inc()
		return fmt.Errorf("send first delivery email: %w", err)
	}

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return s.audit.Record(ctx, tx, audit.AuditEntry{
			ActorType:    domain.AuditActorTypeSystem,
			ActorName:    "first_delivery_worker",
			Action:       audit.AuditEmailFirstDelivery,
			ResourceType: "order",
			ResourceID:   order.ID,
			Metadata:     map[string]any{"order_number": order.Number},
		})
	}); err != nil {
		return fmt.Errorf("audit first delivery sent: %w", err)
	}
	s.metrics.EmailsSent.WithLabelValues("first_delivery", "sent").Inc()
	return nil
}

// mergeConfirmData lays the retail extras over the confirmation's base data.
func mergeConfirmData(extras, base emailtemplates.OrderConfirmData) emailtemplates.OrderConfirmData {
	base.Retail = extras.Retail
	base.Pickup = extras.Pickup
	base.Coffees = extras.Coffees
	base.NextBags = extras.NextBags
	base.ReferralLink = extras.ReferralLink
	base.ReferralOffer = extras.ReferralOffer
	base.AccountURL = extras.AccountURL
	return base
}

// confirmSubject is the spec's "You're in. Order N" for retail; wholesale
// keeps its subject.
func confirmSubject(retail bool, number string) string {
	return orderSummarySubject(retail, false, number)
}

// orderSummarySubject is confirmSubject, plus the subject for an order staff
// revised after it was placed.
func orderSummarySubject(retail, updated bool, number string) string {
	if updated {
		return "Order updated — " + number
	}
	if retail {
		return "You're in. Order " + number
	}
	return "Order confirmed — " + number
}
