package app

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/emailtemplates"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/store"
)

// SendConfirmationEmail sends one subscription-active confirmation for a
// signup, listing every subscription it started. Uses the three-phase pattern
// (read → send → audit).
//
// Every subscription must belong to customerID, or nothing is sent. The job
// names the customer and the subscriptions separately, and the read below is
// unscoped; without this check a crossed or forged job would mail one
// customer's subscriptions to another.
func (s *SubscriptionService) SendConfirmationEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionIDs []uuid.UUID, customerID uuid.UUID) error {
	if len(subscriptionIDs) == 0 {
		return fmt.Errorf("send subscription confirm: no subscriptions named")
	}

	var (
		subs     []*domain.Subscription
		customer *domain.Customer
		lines    []emailtemplates.SubscriptionConfirmLine
	)

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		customer, err = s.customers.GetByID(ctx, tx, customerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", customerID, err)
		}
		for _, id := range subscriptionIDs {
			sub, err := s.subscriptions.GetByIDAsStaff(ctx, tx, id)
			if err != nil {
				return fmt.Errorf("get subscription %s: %w", id, err)
			}
			if sub.CustomerID != customerID {
				return fmt.Errorf("subscription %s is not customer %s's: %w", id, customerID, ErrSubscriptionNotFound)
			}
			plan, err := s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
			if err != nil {
				return fmt.Errorf("get plan %s: %w", sub.PlanID, err)
			}
			productName := "Product"
			if variant, err := s.catalog.GetVariantByID(ctx, tx, sub.VariantID); err == nil {
				if product, err := s.catalog.GetProductByID(ctx, tx, variant.ProductID); err == nil {
					productName = product.Title
				}
			}
			subs = append(subs, sub)
			lines = append(lines, emailtemplates.SubscriptionConfirmLine{
				ProductName:  productName,
				PlanName:     plan.Name,
				Quantity:     sub.Quantity,
				IntervalDays: intervalDays(plan.Interval, plan.IntervalCount),
				NextChargeOn: sub.NextOrderAt,
			})
		}
		return nil
	}); err != nil {
		return err
	}

	// Earliest charge first, and the top-level fields from that line, so
	// "Next charge" is the first money that moves. Ties by product name: the
	// ids arrive in whatever order the lines came off the order, which is not
	// an order anyone chose.
	sort.SliceStable(lines, func(i, j int) bool {
		if !lines[i].NextChargeOn.Equal(lines[j].NextChargeOn) {
			return lines[i].NextChargeOn.Before(lines[j].NextChargeOn)
		}
		return lines[i].ProductName < lines[j].ProductName
	})
	first := lines[0]

	html, text, err := s.email.Renderer.Render("subscription_confirm", emailtemplates.SubscriptionConfirmData{
		CustomerName: customer.FirstName,
		PlanName:     first.PlanName,
		ProductName:  first.ProductName,
		Quantity:     first.Quantity,
		IntervalDays: first.IntervalDays,
		NextChargeOn: first.NextChargeOn,
		Lines:        lines,
		StoreName:    s.email.StoreName,
		StoreURL:     s.email.BaseURL,
		AccountURL:   s.email.BaseURL + "/account/subscriptions",
	})
	if err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_confirm", "failed").Inc()
		return fmt.Errorf("render subscription confirm template: %w", err)
	}

	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: "Your subscription is active",
		HTML:    html,
		Text:    text,
		Tag:     "subscription-confirm",
	}); err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_confirm", "failed").Inc()
		return fmt.Errorf("send subscription confirm email: %w", err)
	}

	// One entry per subscription, so each one's timeline shows it was told.
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		for _, sub := range subs {
			if err := s.audit.Record(ctx, tx, audit.AuditEntry{
				ActorType:    domain.AuditActorTypeSystem,
				ActorName:    "subscription_confirm_worker",
				Action:       audit.AuditEmailSubscriptionConfirmed,
				ResourceType: "subscription",
				ResourceID:   sub.ID,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("audit subscription confirm sent: %w", err)
	}

	s.metrics.EmailsSent.WithLabelValues("subscription_confirm", "sent").Inc()
	return nil
}

// pastDueStageSpecs is the per-rung template, subject, and tag for the dunning
// email ladder, keyed by the stage constants in renewal.go. Escalation lives in
// the copy, not in the frequency: three messages over two weeks, each saying
// something the last one didn't.
var pastDueStageSpecs = map[int]struct {
	template string
	subject  string
	tag      string
}{
	dunningEmailFirst: {
		template: "subscription_past_due",
		subject:  "We couldn't charge your card",
		tag:      "subscription-past-due",
	},
	dunningEmailReminder: {
		template: "subscription_past_due_reminder",
		subject:  "Your coffee's on hold",
		tag:      "subscription-past-due-reminder",
	},
	dunningEmailFinal: {
		template: "subscription_past_due_final",
		subject:  "Last call on your subscription",
		tag:      "subscription-past-due-final",
	},
}

// SendPastDueEmail sends one rung of the past-due email ladder, asking the
// customer to put a working card on file. stage selects the notice; an
// unrecognised stage (including the zero value on a job enqueued before the
// ladder existed) falls back to the first notice, which is the safe default —
// its copy makes sense at any point in the window. Read → send → audit.
func (s *SubscriptionService) SendPastDueEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionIDs []uuid.UUID, customerID uuid.UUID, stage int) error {
	spec, ok := pastDueStageSpecs[stage]
	if !ok {
		spec = pastDueStageSpecs[dunningEmailFirst]
	}
	return s.sendSubscriptionsLifecycleEmail(ctx, pool, subscriptionIDs, customerID, lifecycleEmailSpec{
		templateName: spec.template,
		subject:      spec.subject,
		tag:          spec.tag,
		auditAction:  audit.AuditEmailSubscriptionPastDue,
		actorName:    "subscription_past_due_worker",
		buildData: func(d lifecycleEmailData) any {
			return emailtemplates.SubscriptionPastDueData{
				CustomerName:  d.CustomerName,
				ProductName:   d.ProductName,
				PlanName:      d.PlanName,
				HardDecline:   d.Sub.DunningHardDeclined(),
				EndsOn:        DunningExpiresAt(d.Sub),
				StoreName:     s.email.StoreName,
				StoreURL:      s.email.BaseURL,
				AccountURL:    s.email.BaseURL + "/account/subscriptions",
				UpdateCardURL: s.updateCardURL(d.Sub.ID),
				Lines:         d.Lines,
			}
		},
	})
}

// updateCardURL mints the one-click "fix your card" link. Empty when no signer
// is wired or the secret is unset — the templates fall back to the sign-in link
// rather than emailing a token that could never be verified.
func (s *SubscriptionService) updateCardURL(subscriptionID uuid.UUID) string {
	if s.orderActions == nil || !s.orderActions.Enabled() {
		return ""
	}
	token := s.orderActions.Sign(auth.OrderActionUpdateCard, subscriptionID, time.Now())
	if token == "" {
		return ""
	}
	return fmt.Sprintf("%s/subscriptions/update-card?t=%s",
		strings.TrimRight(s.email.BaseURL, "/"), url.QueryEscape(token))
}

// SendCancellationEmail sends a confirmation that a subscription was cancelled.
// Read → send → audit.
func (s *SubscriptionService) SendCancellationEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionID, customerID uuid.UUID) error {
	return s.sendSubscriptionLifecycleEmail(ctx, pool, subscriptionID, customerID, lifecycleEmailSpec{
		templateName: "subscription_cancelled",
		subject:      "Subscription cancelled",
		tag:          "subscription-cancelled",
		auditAction:  audit.AuditEmailSubscriptionCancelled,
		actorName:    "subscription_cancelled_worker",
		buildData: func(d lifecycleEmailData) any {
			return emailtemplates.SubscriptionCancelledData{
				CustomerName: d.CustomerName,
				ProductName:  d.ProductName,
				PlanName:     d.PlanName,
				StoreName:    s.email.StoreName,
				StoreURL:     s.email.BaseURL,
				AccountURL:   s.email.BaseURL + "/account/subscriptions",
			}
		},
	})
}

// SendDunningEndedEmail tells the customer their subscription has ended because
// the renewal charge never recovered (dunning exhausted). Distinct from a
// customer-initiated cancellation — the copy acknowledges the failed card and
// points them at restarting. Read → send → audit.
func (s *SubscriptionService) SendDunningEndedEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionIDs []uuid.UUID, customerID uuid.UUID) error {
	return s.sendSubscriptionsLifecycleEmail(ctx, pool, subscriptionIDs, customerID, lifecycleEmailSpec{
		templateName: "subscription_dunning_ended",
		subject:      "Your subscription has ended",
		tag:          "subscription-ended",
		auditAction:  audit.AuditEmailSubscriptionEnded,
		actorName:    "subscription_ended_worker",
		buildData: func(d lifecycleEmailData) any {
			return emailtemplates.SubscriptionDunningEndedData{
				CustomerName: d.CustomerName,
				ProductName:  d.ProductName,
				PlanName:     d.PlanName,
				StoreName:    s.email.StoreName,
				StoreURL:     s.email.BaseURL,
				AccountURL:   s.email.BaseURL + "/account/subscriptions",
				Lines:        d.Lines,
			}
		},
	})
}

// SendSkipEmail tells the customer their next shipment has been skipped, when
// the following one bills, and how to put it back if the skip was a mistake.
// Sent for staff-initiated skips too — the customer should hear about a change
// to their schedule regardless of who made it. Read → send → audit.
//
// The undo link is the same shape as the switch-to-pickup link: a signed,
// expiring token that authorizes exactly one narrow, reversible change and
// nothing else. Without a signing secret the link is omitted and the template
// points at the account page instead of printing something unverifiable.
func (s *SubscriptionService) SendSkipEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionID, customerID uuid.UUID, skippedCount int) error {
	var (
		sub         *domain.Subscription
		customer    *domain.Customer
		plan        *domain.SubscriptionPlan
		productName = "your subscription"
	)

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		sub, err = s.subscriptions.GetByIDAsStaff(ctx, tx, subscriptionID)
		if err != nil {
			return fmt.Errorf("get subscription %s: %w", subscriptionID, err)
		}
		customer, err = s.customers.GetByID(ctx, tx, customerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", customerID, err)
		}
		plan, err = s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
		if err != nil {
			return fmt.Errorf("get plan %s: %w", sub.PlanID, err)
		}
		if variant, err := s.catalog.GetVariantByID(ctx, tx, sub.VariantID); err == nil {
			if product, err := s.catalog.GetProductByID(ctx, tx, variant.ProductID); err == nil {
				productName = product.Title
			}
		}
		return nil
	}); err != nil {
		return err
	}

	// The date the skip moved away from. Read from the undo snapshot so the
	// email states what actually changed; if the snapshot has already been
	// retired (a renewal or another change landed first) the mail still goes
	// out, just without the "was billing" comparison or the undo link.
	var previousOrderOn time.Time
	undoURL := ""
	if undo, ok := sub.SkipUndo(); ok && undo.AppliedNextOrderAt.Equal(sub.NextOrderAt) {
		previousOrderOn = undo.NextOrderAt
		undoURL = s.undoSkipURL(sub.ID)
	}

	html, text, err := s.email.Renderer.Render("subscription_skipped", emailtemplates.SubscriptionSkippedData{
		CustomerName:    customer.FirstName,
		ProductName:     productName,
		PlanName:        plan.Name,
		SkippedCount:    skippedCount,
		PreviousOrderOn: previousOrderOn,
		NextChargeOn:    sub.NextOrderAt,
		UndoURL:         undoURL,
		StoreName:       s.email.StoreName,
		StoreURL:        s.email.BaseURL,
		AccountURL:      s.email.BaseURL + "/account/subscriptions",
	})
	if err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_skipped", "failed").Inc()
		return fmt.Errorf("render subscription skipped template: %w", err)
	}

	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: "Your next shipment is skipped",
		HTML:    html,
		Text:    text,
		Tag:     "subscription-skipped",
	}); err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_skipped", "failed").Inc()
		return fmt.Errorf("send subscription skipped email: %w", err)
	}

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return s.audit.Record(ctx, tx, audit.AuditEntry{
			ActorType:    domain.AuditActorTypeSystem,
			ActorName:    "subscription_skipped_worker",
			Action:       audit.AuditEmailSubscriptionSkipped,
			ResourceType: "subscription",
			ResourceID:   sub.ID,
		})
	}); err != nil {
		return fmt.Errorf("audit subscription skipped email sent: %w", err)
	}

	s.metrics.EmailsSent.WithLabelValues("subscription_skipped", "sent").Inc()
	return nil
}

// SendSkipUndoneEmail tells the customer a skip has been reversed and their
// next shipment now bills sooner. Sent only for staff-initiated undos: a
// customer who undid it themselves — from the emailed link or their account —
// has already seen it confirmed on screen, and a second notice would be noise.
// skippedTo is passed in rather than read back, because undoing clears the
// snapshot that held it. Read → send → audit.
func (s *SubscriptionService) SendSkipUndoneEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionID, customerID uuid.UUID, skippedTo time.Time) error {
	var (
		sub         *domain.Subscription
		customer    *domain.Customer
		plan        *domain.SubscriptionPlan
		productName = "your subscription"
	)

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		sub, err = s.subscriptions.GetByIDAsStaff(ctx, tx, subscriptionID)
		if err != nil {
			return fmt.Errorf("get subscription %s: %w", subscriptionID, err)
		}
		customer, err = s.customers.GetByID(ctx, tx, customerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", customerID, err)
		}
		plan, err = s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
		if err != nil {
			return fmt.Errorf("get plan %s: %w", sub.PlanID, err)
		}
		if variant, err := s.catalog.GetVariantByID(ctx, tx, sub.VariantID); err == nil {
			if product, err := s.catalog.GetProductByID(ctx, tx, variant.ProductID); err == nil {
				productName = product.Title
			}
		}
		return nil
	}); err != nil {
		return err
	}

	html, text, err := s.email.Renderer.Render("subscription_skip_undone", emailtemplates.SubscriptionSkipUndoneData{
		CustomerName: customer.FirstName,
		ProductName:  productName,
		PlanName:     plan.Name,
		SkippedTo:    skippedTo,
		NextChargeOn: sub.NextOrderAt,
		StoreName:    s.email.StoreName,
		StoreURL:     s.email.BaseURL,
		AccountURL:   s.email.BaseURL + "/account/subscriptions",
	})
	if err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_skip_undone", "failed").Inc()
		return fmt.Errorf("render subscription skip undone template: %w", err)
	}

	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: "Your skipped shipment is back on",
		HTML:    html,
		Text:    text,
		Tag:     "subscription-skip-undone",
	}); err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_skip_undone", "failed").Inc()
		return fmt.Errorf("send subscription skip undone email: %w", err)
	}

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return s.audit.Record(ctx, tx, audit.AuditEntry{
			ActorType:    domain.AuditActorTypeSystem,
			ActorName:    "subscription_skip_undone_worker",
			Action:       audit.AuditEmailSubscriptionSkipUndone,
			ResourceType: "subscription",
			ResourceID:   sub.ID,
		})
	}); err != nil {
		return fmt.Errorf("audit subscription skip undone email sent: %w", err)
	}

	s.metrics.EmailsSent.WithLabelValues("subscription_skip_undone", "sent").Inc()
	return nil
}

// SendResumeEmail tells the customer their paused subscription is live again
// and — the part that matters — the date their card is charged for it. Resume
// bills at the next renewal window rather than a full interval out, so this is
// the only warning they get before money moves, and it is sent for staff
// resumes too: it is the customer's card, whoever pressed the button.
// Read → send → audit.
func (s *SubscriptionService) SendResumeEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionID, customerID uuid.UUID) error {
	var (
		sub         *domain.Subscription
		customer    *domain.Customer
		plan        *domain.SubscriptionPlan
		productName = "your subscription"
	)

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		sub, err = s.subscriptions.GetByIDAsStaff(ctx, tx, subscriptionID)
		if err != nil {
			return fmt.Errorf("get subscription %s: %w", subscriptionID, err)
		}
		customer, err = s.customers.GetByID(ctx, tx, customerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", customerID, err)
		}
		plan, err = s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
		if err != nil {
			return fmt.Errorf("get plan %s: %w", sub.PlanID, err)
		}
		if variant, err := s.catalog.GetVariantByID(ctx, tx, sub.VariantID); err == nil {
			if product, err := s.catalog.GetProductByID(ctx, tx, variant.ProductID); err == nil {
				productName = product.Title
			}
		}
		return nil
	}); err != nil {
		return err
	}

	// The stored next_order_at, never a recomputed one: the customer must be
	// told the date the scheduler will actually act on.
	html, text, err := s.email.Renderer.Render("subscription_resumed", emailtemplates.SubscriptionResumedData{
		CustomerName: customer.FirstName,
		ProductName:  productName,
		PlanName:     plan.Name,
		NextChargeOn: sub.NextOrderAt,
		StoreName:    s.email.StoreName,
		StoreURL:     s.email.BaseURL,
		AccountURL:   s.email.BaseURL + "/account/subscriptions",
	})
	if err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_resumed", "failed").Inc()
		return fmt.Errorf("render subscription resumed template: %w", err)
	}

	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: "Your subscription is back on",
		HTML:    html,
		Text:    text,
		Tag:     "subscription-resumed",
	}); err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_resumed", "failed").Inc()
		return fmt.Errorf("send subscription resumed email: %w", err)
	}

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return s.audit.Record(ctx, tx, audit.AuditEntry{
			ActorType:    domain.AuditActorTypeSystem,
			ActorName:    "subscription_resumed_worker",
			Action:       audit.AuditEmailSubscriptionResumed,
			ResourceType: "subscription",
			ResourceID:   sub.ID,
		})
	}); err != nil {
		return fmt.Errorf("audit subscription resumed email sent: %w", err)
	}

	s.metrics.EmailsSent.WithLabelValues("subscription_resumed", "sent").Inc()
	return nil
}

// undoSkipURL mints the one-click undo link. Empty when no signer is wired or
// the secret is unset — callers omit the link rather than emailing one that
// could never be verified.
func (s *SubscriptionService) undoSkipURL(subscriptionID uuid.UUID) string {
	if s.orderActions == nil || !s.orderActions.Enabled() {
		return ""
	}
	token := s.orderActions.Sign(auth.OrderActionUndoSkip, subscriptionID, time.Now())
	if token == "" {
		return ""
	}
	return fmt.Sprintf("%s/subscriptions/undo-skip?t=%s",
		strings.TrimRight(s.email.BaseURL, "/"), url.QueryEscape(token))
}

// lifecycleEmailSpec captures the per-template specifics for past-due and
// cancellation emails — they share the same read-shape (sub + customer + plan +
// product) and the same three-phase send pattern, so the loader is hoisted
// into one helper.
type lifecycleEmailSpec struct {
	templateName string
	subject      string
	tag          string
	auditAction  string
	actorName    string
	buildData    func(lifecycleEmailData) any
}

// lifecycleEmailData is what the loader resolved before rendering. The
// subscription is included because the past-due ladder needs more than display
// names — it reads the dunning state to decide its copy and to mint a one-click
// card link. With several subscriptions, the names and Sub are the first's and
// Lines names them all; with one, Lines is nil.
type lifecycleEmailData struct {
	CustomerName string
	ProductName  string
	PlanName     string
	Sub          *domain.Subscription
	Lines        []emailtemplates.SubscriptionLine
}

func (s *SubscriptionService) sendSubscriptionLifecycleEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionID, customerID uuid.UUID, spec lifecycleEmailSpec) error {
	return s.sendSubscriptionsLifecycleEmail(ctx, pool, []uuid.UUID{subscriptionID}, customerID, spec)
}

// sendSubscriptionsLifecycleEmail sends one mail about several subscriptions —
// a box whose one charge failed. Every one must be the customer's: the job
// names them separately, and a crossed job would otherwise mail one customer's
// subscriptions to another.
func (s *SubscriptionService) sendSubscriptionsLifecycleEmail(ctx context.Context, pool *pgxpool.Pool, subscriptionIDs []uuid.UUID, customerID uuid.UUID, spec lifecycleEmailSpec) error {
	if len(subscriptionIDs) == 0 {
		return fmt.Errorf("send %s: no subscriptions named", spec.templateName)
	}
	var (
		subs     []*domain.Subscription
		customer *domain.Customer
		lines    []emailtemplates.SubscriptionLine
	)

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		customer, err = s.customers.GetByID(ctx, tx, customerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", customerID, err)
		}
		for _, id := range subscriptionIDs {
			sub, err := s.subscriptions.GetByIDAsStaff(ctx, tx, id)
			if err != nil {
				return fmt.Errorf("get subscription %s: %w", id, err)
			}
			if sub.CustomerID != customerID {
				return fmt.Errorf("subscription %s is not customer %s's: %w", id, customerID, ErrSubscriptionNotFound)
			}
			plan, err := s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
			if err != nil {
				return fmt.Errorf("get plan %s: %w", sub.PlanID, err)
			}
			productName := "your subscription"
			if variant, err := s.catalog.GetVariantByID(ctx, tx, sub.VariantID); err == nil {
				if product, err := s.catalog.GetProductByID(ctx, tx, variant.ProductID); err == nil {
					productName = product.Title
				}
			}
			subs = append(subs, sub)
			lines = append(lines, emailtemplates.SubscriptionLine{ProductName: productName, PlanName: plan.Name})
		}
		return nil
	}); err != nil {
		return err
	}

	data := lifecycleEmailData{
		CustomerName: customer.FirstName,
		ProductName:  lines[0].ProductName,
		PlanName:     lines[0].PlanName,
		Sub:          subs[0],
	}
	if len(lines) > 1 {
		data.Lines = lines
	}
	html, text, err := s.email.Renderer.Render(spec.templateName, spec.buildData(data))
	if err != nil {
		s.metrics.EmailsSent.WithLabelValues(spec.templateName, "failed").Inc()
		return fmt.Errorf("render %s template: %w", spec.templateName, err)
	}

	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: spec.subject,
		HTML:    html,
		Text:    text,
		Tag:     spec.tag,
	}); err != nil {
		s.metrics.EmailsSent.WithLabelValues(spec.templateName, "failed").Inc()
		return fmt.Errorf("send %s email: %w", spec.templateName, err)
	}

	// One entry per subscription, so each one's history shows the mail.
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		for _, sub := range subs {
			if err := s.audit.Record(ctx, tx, audit.AuditEntry{
				ActorType:    domain.AuditActorTypeSystem,
				ActorName:    spec.actorName,
				Action:       spec.auditAction,
				ResourceType: "subscription",
				ResourceID:   sub.ID,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("audit %s sent: %w", spec.templateName, err)
	}

	s.metrics.EmailsSent.WithLabelValues(spec.templateName, "sent").Inc()
	return nil
}

// SendChangeEmail tells a customer what they changed on a subscription, or
// that they added a coffee to a box, and when it takes effect. Read → send →
// audit. The subscription must belong to n.CustomerID, or nothing is sent: the
// read is unscoped, and a crossed job must not mail one customer's coffee to
// another.
func (s *SubscriptionService) SendChangeEmail(ctx context.Context, pool *pgxpool.Pool, n SubscriptionChangeNotice) error {
	var (
		sub      *domain.Subscription
		customer *domain.Customer
		data     emailtemplates.SubscriptionChangedData
	)
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		sub, err = s.subscriptions.GetByIDAsStaff(ctx, tx, n.SubscriptionID)
		if err != nil {
			return fmt.Errorf("get subscription %s: %w", n.SubscriptionID, err)
		}
		if sub.CustomerID != n.CustomerID {
			return fmt.Errorf("subscription %s for customer %s: %w", sub.ID, n.CustomerID, ErrSubscriptionNotFound)
		}
		customer, err = s.customers.GetByID(ctx, tx, n.CustomerID)
		if err != nil {
			return fmt.Errorf("get customer %s: %w", n.CustomerID, err)
		}
		data, err = s.changeEmailData(ctx, tx, sub, n)
		return err
	}); err != nil {
		return err
	}
	data.CustomerName = customer.FirstName
	data.NextShipOn = sub.NextOrderAt
	data.Paused = sub.Status == domain.SubscriptionStatusPaused
	data.StoreName = s.email.StoreName
	data.StoreURL = s.email.BaseURL
	data.AccountURL = s.email.BaseURL + "/account/subscriptions"

	subject := "Your subscription is updated"
	if n.Added {
		subject = "Added to your next shipment"
	}
	if n.FollowOn {
		subject = fmt.Sprintf("%s has sold out: your subscription is now %s", data.OldProductName, data.ProductName)
	}
	html, text, err := s.email.Renderer.Render("subscription_changed", data)
	if err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_changed", "failed").Inc()
		return fmt.Errorf("render subscription changed template: %w", err)
	}
	if _, err := s.email.Mailer.Send(ctx, email.Message{
		From:    s.email.FromAddr,
		To:      customer.Email,
		Subject: subject,
		HTML:    html,
		Text:    text,
		Tag:     "subscription-changed",
	}); err != nil {
		s.metrics.EmailsSent.WithLabelValues("subscription_changed", "failed").Inc()
		return fmt.Errorf("send subscription changed email: %w", err)
	}

	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return s.audit.Record(ctx, tx, audit.AuditEntry{
			ActorType:    domain.AuditActorTypeSystem,
			ActorName:    "subscription_changed_worker",
			Action:       audit.AuditEmailSubscriptionChanged,
			ResourceType: "subscription",
			ResourceID:   sub.ID,
		})
	}); err != nil {
		return fmt.Errorf("audit subscription changed email sent: %w", err)
	}
	s.metrics.EmailsSent.WithLabelValues("subscription_changed", "sent").Inc()
	return nil
}

// changeEmailData names what changed, in the words the customer chose from.
func (s *SubscriptionService) changeEmailData(ctx context.Context, tx pgx.Tx, sub *domain.Subscription, n SubscriptionChangeNotice) (emailtemplates.SubscriptionChangedData, error) {
	data := emailtemplates.SubscriptionChangedData{Added: n.Added, PlanChanged: n.NewPlanID != nil && !n.Added}

	product, err := s.coffeeName(ctx, tx, sub.VariantID)
	if err != nil {
		return data, err
	}
	data.ProductName = product

	planName := func(id *uuid.UUID) (string, error) {
		plan, err := s.subscriptions.GetPlanByID(ctx, tx, *id)
		if err != nil {
			return "", fmt.Errorf("get plan %s: %w", *id, err)
		}
		return plan.Name, nil
	}

	if n.FollowOn {
		return s.followOnEmailData(ctx, tx, sub, n, data)
	}

	if n.Added {
		plan, err := planName(n.NewPlanID)
		if err != nil {
			return data, err
		}
		data.Rows = []emailtemplates.SubscriptionChangeRow{
			{Label: "Coffee", Now: product},
			{Label: "How many", Now: fmt.Sprintf("%d", n.NewQuantity)},
			{Label: "How often", Now: plan},
		}
		return data, nil
	}

	if n.NewVariantID != nil {
		was, err := s.optionLabel(ctx, tx, *n.OldVariantID)
		if err != nil {
			return data, err
		}
		now, err := s.optionLabel(ctx, tx, *n.NewVariantID)
		if err != nil {
			return data, err
		}
		data.Rows = append(data.Rows, emailtemplates.SubscriptionChangeRow{Label: "Grind & size", Was: was, Now: now})
	}
	if n.NewQuantity != 0 {
		data.Rows = append(data.Rows, emailtemplates.SubscriptionChangeRow{
			Label: "How many", Was: fmt.Sprintf("%d", n.OldQuantity), Now: fmt.Sprintf("%d", n.NewQuantity),
		})
	}
	if n.NewPlanID != nil {
		was, err := planName(n.OldPlanID)
		if err != nil {
			return data, err
		}
		now, err := planName(n.NewPlanID)
		if err != nil {
			return data, err
		}
		data.Rows = append(data.Rows, emailtemplates.SubscriptionChangeRow{Label: "How often", Was: was, Now: now})
	}
	return data, nil
}

// followOnEmailData names the sold-out coffee and its follow-on, and the price
// per bag at the subscription's plan discount when the follow-on's differs.
// Prices are read when the email sends, as the coffee names are.
func (s *SubscriptionService) followOnEmailData(ctx context.Context, tx pgx.Tx, sub *domain.Subscription, n SubscriptionChangeNotice, data emailtemplates.SubscriptionChangedData) (emailtemplates.SubscriptionChangedData, error) {
	data.FollowOn = true
	title := func(variantID uuid.UUID) (string, error) {
		v, err := s.catalog.GetVariantByID(ctx, tx, variantID)
		if err != nil {
			return "", fmt.Errorf("get variant %s: %w", variantID, err)
		}
		p, err := s.catalog.GetProductByID(ctx, tx, v.ProductID)
		if err != nil {
			return "", fmt.Errorf("get product %s: %w", v.ProductID, err)
		}
		return p.Title, nil
	}
	var err error
	if data.OldProductName, err = title(*n.OldVariantID); err != nil {
		return data, err
	}
	if data.ProductName, err = title(*n.NewVariantID); err != nil {
		return data, err
	}
	was, err := s.coffeeName(ctx, tx, *n.OldVariantID)
	if err != nil {
		return data, err
	}
	now, err := s.coffeeName(ctx, tx, *n.NewVariantID)
	if err != nil {
		return data, err
	}
	data.Rows = []emailtemplates.SubscriptionChangeRow{{Label: "Coffee", Was: was, Now: now}}

	plan, err := s.subscriptions.GetPlanByID(ctx, tx, sub.PlanID)
	if err != nil {
		return data, fmt.Errorf("get plan %s: %w", sub.PlanID, err)
	}
	_, oldBase, err := s.variantWithPrice(ctx, tx, *n.OldVariantID)
	if err != nil {
		return data, err
	}
	_, newBase, err := s.variantWithPrice(ctx, tx, *n.NewVariantID)
	if err != nil {
		return data, err
	}
	oldUnit, newUnit := planUnitPrice(oldBase, plan.DiscountPct), planUnitPrice(newBase, plan.DiscountPct)
	if oldUnit != newUnit {
		dollars := func(c int) string { return fmt.Sprintf("$%d.%02d", c/100, c%100) }
		data.Rows = append(data.Rows, emailtemplates.SubscriptionChangeRow{Label: "Price per bag", Was: dollars(oldUnit), Now: dollars(newUnit)})
	}
	return data, nil
}

// coffeeName is the product's title, with its grind and size when it has them:
// "Switchblade Espresso (Whole Bean · 12oz)".
func (s *SubscriptionService) coffeeName(ctx context.Context, tx pgx.Tx, variantID uuid.UUID) (string, error) {
	variant, err := s.catalog.GetVariantByID(ctx, tx, variantID)
	if err != nil {
		return "", fmt.Errorf("get variant %s: %w", variantID, err)
	}
	product, err := s.catalog.GetProductByID(ctx, tx, variant.ProductID)
	if err != nil {
		return "", fmt.Errorf("get product %s: %w", variant.ProductID, err)
	}
	label, err := s.optionLabel(ctx, tx, variantID)
	if err != nil {
		return "", err
	}
	if label == "" {
		return product.Title, nil
	}
	return product.Title + " (" + label + ")", nil
}

// optionLabel is a variant's option values as a customer reads them,
// "Whole Bean · 12oz", the way CatalogService.VariantLabel joins them. Empty
// for a product with no options.
func (s *SubscriptionService) optionLabel(ctx context.Context, tx pgx.Tx, variantID uuid.UUID) (string, error) {
	labels, err := s.catalog.ListVariantOptionLabels(ctx, tx, variantID)
	if err != nil {
		return "", fmt.Errorf("list variant option labels: %w", err)
	}
	return strings.Join(labels, " · "), nil
}
