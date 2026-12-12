package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/emailtemplates"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

func newHeadsUpService(t *testing.T, sender email.Sender) *app.SubscriptionService {
	t.Helper()
	renderer, err := emailtemplates.New(time.UTC)
	require.NoError(t, err)
	return app.NewSubscriptionService(store.NewSubscriptionStore(nil), store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry()).
		WithEmail(app.EmailEnv{
			Mailer: sender, Renderer: renderer, FromAddr: "shop@example.com",
			BaseURL: "https://example.com", StoreName: "Rockabilly Roasting Co.",
		}, store.NewCustomerStore(), store.NewCatalogStore()).
		WithCatalog(store.NewCatalogStore(), store.NewPricingStore())
}

// renewingSubscription is an active subscription at $18.00 a bag on a 10%
// plan, renewing at renewsAt.
func renewingSubscription(t *testing.T, customer *domain.Customer, addr *domain.Address, title string, renewsAt time.Time) *domain.Subscription {
	t.Helper()
	ctx := context.Background()
	sub := committedSubscription(t, customer, addr, title, domain.SubscriptionIntervalEvery30Days)
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	testutil.SetBasePriceForVariant(t, tx, sub.VariantID, 1800, "USD")
	_, err = tx.Exec(ctx, `UPDATE subscription_plans SET discount_pct = 10 WHERE id = $1`, sub.PlanID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE subscriptions SET next_order_at = $2, status = 'active' WHERE id = $1`, sub.ID, renewsAt)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = testPool.Exec(bg, `DELETE FROM audit_log WHERE resource_id = $1`, sub.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM prices WHERE price_set_id IN (SELECT id FROM price_sets WHERE variant_id = $1)`, sub.VariantID)
		_, _ = testPool.Exec(bg, `DELETE FROM price_sets WHERE variant_id = $1`, sub.VariantID)
	})
	return sub
}

func sentTo(sender *email.TestSender, to string) []email.Message {
	var out []email.Message
	for _, m := range sender.Sent {
		if m.To == to {
			out = append(out, m)
		}
	}
	return out
}

func TestSendRenewalHeadsUps(t *testing.T) {
	ctx := context.Background()
	loc, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)
	// Far ahead, so no other test's subscription renews in the window.
	now := time.Date(2031, 3, 10, 8, 0, 0, 0, loc)    // a Monday
	renews := time.Date(2031, 3, 13, 2, 0, 0, 0, loc) // Thursday, three days on

	customer, addr := committedCustomer(t)
	a := renewingSubscription(t, customer, addr, "Chop Top "+uuid.NewString()[:6], renews)
	b := renewingSubscription(t, customer, addr, "Ethiopia "+uuid.NewString()[:6], renews)
	sender := email.NewTestSender()
	svc := newHeadsUpService(t, sender)

	t.Run("one email for the box, in the spec's words", func(t *testing.T) {
		_, err := svc.SendRenewalHeadsUps(ctx, testPool, now, loc)
		require.NoError(t, err)
		mine := sentTo(sender, customer.Email)
		require.Len(t, mine, 1)
		msg := mine[0]
		assert.Equal(t, "Your next bag roasts Thursday", msg.Subject)
		assert.Contains(t, msg.Text, "Heads up. Your next Daily Grind order is coming.")
		assert.Contains(t, msg.Text, productTitleOf(t, a))
		assert.Contains(t, msg.Text, productTitleOf(t, b))
		// Two bags at $18.00 less 10%.
		assert.Contains(t, msg.Text, "Roasts and charges on March 13, 2031: $32.40 plus shipping.")
		assert.Contains(t, msg.Text, "Still good? Do nothing.")
		assert.Contains(t, msg.Text, "Kagen\nRockabilly Roasting Co.")
		assert.Contains(t, msg.HTML, ">Skip this one</a>")
		assert.Contains(t, msg.HTML, ">Swap the roast</a>")
		assert.Contains(t, msg.HTML, ">Pause</a>")
	})

	t.Run("a second run that day sends nothing", func(t *testing.T) {
		_, err := svc.SendRenewalHeadsUps(ctx, testPool, now.Add(time.Hour), loc)
		require.NoError(t, err)
		assert.Len(t, sentTo(sender, customer.Email), 1)
	})

	t.Run("a renewal two days out isn't in today's window", func(t *testing.T) {
		_, err := svc.SendRenewalHeadsUps(ctx, testPool, now.AddDate(0, 0, 1), loc)
		require.NoError(t, err)
		assert.Len(t, sentTo(sender, customer.Email), 1)
	})

	t.Run("a date moved by a skip gets its own heads-up", func(t *testing.T) {
		moved := renews.AddDate(0, 0, 7)
		_, err := testPool.Exec(ctx, `UPDATE subscriptions SET next_order_at = $2 WHERE id = $1`, a.ID, moved)
		require.NoError(t, err)
		_, err = svc.SendRenewalHeadsUps(ctx, testPool, now.AddDate(0, 0, 7), loc)
		require.NoError(t, err)
		mine := sentTo(sender, customer.Email)
		require.Len(t, mine, 2)
		assert.Contains(t, mine[1].Text, productTitleOf(t, a))
		assert.NotContains(t, mine[1].Text, productTitleOf(t, b))
	})

	t.Run("a failed send gives the marks back", func(t *testing.T) {
		other, otherAddr := committedCustomer(t)
		c := renewingSubscription(t, other, otherAddr, "Bike Blend "+uuid.NewString()[:6], renews)
		failing := newHeadsUpService(t, &failingSender{})
		_, err := failing.SendRenewalHeadsUps(ctx, testPool, now, loc)
		require.Error(t, err)
		var mark *time.Time
		require.NoError(t, testPool.QueryRow(ctx, `SELECT heads_up_for FROM subscriptions WHERE id = $1`, c.ID).Scan(&mark))
		assert.Nil(t, mark)
	})

	t.Run("a paused subscription gets none", func(t *testing.T) {
		other, otherAddr := committedCustomer(t)
		c := renewingSubscription(t, other, otherAddr, "Cascadia "+uuid.NewString()[:6], renews.AddDate(0, 0, 14))
		_, err := testPool.Exec(ctx, `UPDATE subscriptions SET status = 'paused' WHERE id = $1`, c.ID)
		require.NoError(t, err)
		_, err = svc.SendRenewalHeadsUps(ctx, testPool, now.AddDate(0, 0, 14), loc)
		require.NoError(t, err)
		assert.Empty(t, sentTo(sender, other.Email))
	})
}
