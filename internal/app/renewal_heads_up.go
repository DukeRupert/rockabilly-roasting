package app

import (
	"context"
	"errors"
	"fmt"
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

// HeadsUpLead is how far ahead of a renewal its heads-up email goes.
const HeadsUpLead = 3

// planUnitPrice is a bag's price on a plan: the base price less the plan's
// discount. Renewal charges this, and the heads-up quotes it.
func planUnitPrice(base, discountPct int) int {
	if discountPct > 0 {
		return base - (base * discountPct / 100)
	}
	return base
}

// headsUpWindow is the merchant-local day HeadsUpLead days after now's day:
// [start, end).
func headsUpWindow(now time.Time, loc *time.Location) (time.Time, time.Time) {
	local := now.In(loc)
	start := time.Date(local.Year(), local.Month(), local.Day()+HeadsUpLead, 0, 0, 0, 0, loc)
	return start, start.AddDate(0, 0, 1)
}

// headsUpGroup is the subscriptions one heads-up covers: a customer's bags
// renewing at the same moment (a box renews together).
type headsUpGroup struct {
	customerID uuid.UUID
	at         time.Time
	subs       []domain.Subscription
}

// SendRenewalHeadsUps emails every customer whose subscriptions renew
// HeadsUpLead days from today, one email per customer and renewal time. Each
// subscription is marked for its renewal date, so a re-run sends nothing new
// and a skip that moves the date earns a fresh heads-up. A failed send gives
// its marks back for the next run. Returns how many emails went.
func (s *SubscriptionService) SendRenewalHeadsUps(ctx context.Context, pool *pgxpool.Pool, now time.Time, loc *time.Location) (int, error) {
	from, to := headsUpWindow(now, loc)
	var groups []*headsUpGroup
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		ids, err := s.subscriptions.ListHeadsUpDue(ctx, tx, from, to)
		if err != nil {
			return err
		}
		index := map[string]*headsUpGroup{}
		for _, id := range ids {
			sub, err := s.subscriptions.GetByIDAsStaff(ctx, tx, id)
			if err != nil {
				return fmt.Errorf("get subscription %s: %w", id, err)
			}
			key := sub.CustomerID.String() + sub.NextOrderAt.UTC().Format(time.RFC3339)
			g, ok := index[key]
			if !ok {
				g = &headsUpGroup{customerID: sub.CustomerID, at: sub.NextOrderAt}
				index[key] = g
				groups = append(groups, g)
			}
			g.subs = append(g.subs, *sub)
		}
		return nil
	}); err != nil {
		return 0, err
	}

	sent := 0
	var errs []error
	for _, g := range groups {
		ok, err := s.sendHeadsUp(ctx, pool, g, loc)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			sent++
		}
	}
	return sent, errors.Join(errs...)
}

// sendHeadsUp claims, renders and sends one group's email.
func (s *SubscriptionService) sendHeadsUp(ctx context.Context, pool *pgxpool.Pool, g *headsUpGroup, loc *time.Location) (bool, error) {
	var (
		customer *domain.Customer
		claimed  []uuid.UUID
		lines    []string
		amount   int
	)
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		c, err := s.customers.GetByID(ctx, tx, g.customerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", g.customerID, err)
		}
		customer = c
		for _, sub := range g.subs {
			won, err := s.subscriptions.ClaimHeadsUp(ctx, tx, sub.ID, sub.NextOrderAt)
			if err != nil {
				return err
			}
			if !won {
				continue
			}
			claimed = append(claimed, sub.ID)
			line, price, err := s.headsUpLine(ctx, tx, sub)
			if err != nil {
				return err
			}
			lines = append(lines, line)
			amount += price
		}
		return nil
	}); err != nil {
		return false, err
	}
	if len(claimed) == 0 {
		return false, nil
	}

	release := func() {
		_ = store.Tx(ctx, pool, func(tx pgx.Tx) error {
			for _, id := range claimed {
				if err := s.subscriptions.ReleaseHeadsUp(ctx, tx, id); err != nil {
					return err
				}
			}
			return nil
		})
	}
	day := g.at.In(loc).Weekday().String()
	html, text, err := s.email.Renderer.Render("renewal_heads_up", emailtemplates.RenewalHeadsUpData{
		CustomerName: customer.FirstName,
		Day:          day,
		On:           g.at,
		Lines:        lines,
		Amount:       amount,
		AccountURL:   s.email.BaseURL + "/account/subscriptions",
		StoreName:    s.email.StoreName,
		StoreURL:     s.email.BaseURL,
	})
	if err != nil {
		release()
		s.metrics.EmailsSent.WithLabelValues("renewal_heads_up", "failed").Inc()
		return false, fmt.Errorf("render renewal heads-up: %w", err)
	}
	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: "Your next bag roasts " + day,
		HTML:    html,
		Text:    text,
		Tag:     "renewal-heads-up",
	}); err != nil {
		release()
		s.metrics.EmailsSent.WithLabelValues("renewal_heads_up", "failed").Inc()
		return false, fmt.Errorf("send renewal heads-up to customer %s: %w", customer.ID, err)
	}

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		for _, id := range claimed {
			if err := s.audit.Record(ctx, tx, audit.AuditEntry{
				ActorType:    domain.AuditActorTypeSystem,
				ActorName:    "renewal_heads_up_sweep",
				Action:       audit.AuditEmailRenewalHeadsUp,
				ResourceType: "subscription",
				ResourceID:   id,
				Metadata:     map[string]any{"renews_at": g.at.UTC().Format(time.RFC3339)},
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return true, fmt.Errorf("audit renewal heads-up: %w", err)
	}
	s.metrics.EmailsSent.WithLabelValues("renewal_heads_up", "sent").Inc()
	return true, nil
}

// headsUpLine is one bag in the spec's words, "Chop Top, 12oz, whole bean",
// with what renewal will charge for it.
func (s *SubscriptionService) headsUpLine(ctx context.Context, tx pgx.Tx, sub domain.Subscription) (string, int, error) {
	variant, err := s.catalog.GetVariantByID(ctx, tx, sub.VariantID)
	if err != nil {
		return "", 0, fmt.Errorf("get variant %s: %w", sub.VariantID, err)
	}
	product, err := s.catalog.GetProductByID(ctx, tx, variant.ProductID)
	if err != nil {
		return "", 0, fmt.Errorf("get product %s: %w", variant.ProductID, err)
	}
	parts := []string{product.Title}
	if labels, err := s.catalog.ListVariantOptionLabels(ctx, tx, sub.VariantID); err == nil {
		for _, l := range labels {
			parts = append(parts, strings.ToLower(strings.TrimSpace(l)))
		}
	}
	line := strings.Join(parts, ", ")
	if sub.Quantity > 1 {
		line = fmt.Sprintf("%d × %s", sub.Quantity, line)
	}
	plan, err := s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
	if err != nil {
		return "", 0, fmt.Errorf("get plan %s: %w", sub.PlanID, err)
	}
	price, err := s.pricing.GetBasePrice(ctx, tx, sub.VariantID, "USD")
	if err != nil {
		return "", 0, fmt.Errorf("get price for %s: %w", sub.VariantID, err)
	}
	return line, planUnitPrice(price.Amount, plan.DiscountPct) * sub.Quantity, nil
}
