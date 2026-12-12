package app_test

import (
	"context"
	"errors"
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

// failingSender refuses every message, like Postmark down.
type failingSender struct{ email.TestSender }

func (f *failingSender) Send(context.Context, email.Message) (*email.SendResult, error) {
	return nil, errors.New("postmark down")
}

func newMemberEmailOrderService(t *testing.T, sender email.Sender) *app.OrderService {
	t.Helper()
	renderer, err := emailtemplates.New(time.UTC)
	require.NoError(t, err)
	return app.NewOrderService(store.NewOrderStore(nil), audit.NewAuditWriter(), metrics.NewRegistry()).
		WithEmail(app.EmailEnv{
			Mailer: sender, Renderer: renderer, FromAddr: "shop@example.com",
			BaseURL: "https://example.com", StoreName: "Rockabilly Roasting Co.",
		}, store.NewCustomerStore(), store.NewCustomerUserStore(), store.NewCatalogStore(), store.NewSubscriptionStore(nil))
}

// committedSignupOrder is a subscription signup order in the given
// fulfillment status, committed so the service's own transactions see it.
func committedSignupOrder(t *testing.T, status domain.FulfillmentStatus) (*domain.Order, *domain.Customer) {
	t.Helper()
	ctx := context.Background()
	customer, addr := committedCustomer(t)
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	order := testutil.CreateOrder(t, tx, customer.ID, addr.ID, addr.ID, testutil.WithFulfillmentStatus(status))
	_, err = tx.Exec(ctx, `UPDATE orders SET metadata = '{"subscription_signup": true}' WHERE id = $1`, order.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = testPool.Exec(bg, `DELETE FROM audit_log WHERE resource_id = $1`, order.ID)
		_, _ = testPool.Exec(bg, `DELETE FROM orders WHERE id = $1`, order.ID)
	})
	return order, customer
}

func firstDeliveryMark(t *testing.T, orderID uuid.UUID) *time.Time {
	t.Helper()
	var at *time.Time
	require.NoError(t, testPool.QueryRow(context.Background(),
		`SELECT first_delivery_emailed_at FROM orders WHERE id = $1`, orderID).Scan(&at))
	return at
}

func TestSendFirstDeliveryEmail(t *testing.T) {
	ctx := context.Background()

	t.Run("goes once, however many jobs ask", func(t *testing.T) {
		sender := email.NewTestSender()
		svc := newMemberEmailOrderService(t, sender)
		order, customer := committedSignupOrder(t, domain.FulfillmentStatusShipped)

		require.NoError(t, svc.SendFirstDeliveryEmail(ctx, testPool, order.ID, customer.ID))
		require.NoError(t, svc.SendFirstDeliveryEmail(ctx, testPool, order.ID, customer.ID))

		require.Len(t, sender.Sent, 1)
		msg := sender.Sent[0]
		assert.Equal(t, customer.Email, msg.To)
		assert.Equal(t, "Your coffee's here. Open the bag.", msg.Subject)
		assert.Contains(t, msg.HTML, "That&rsquo;s what fresh does.")
		assert.Contains(t, msg.HTML, "Kagen")
		assert.Contains(t, msg.Text, "Smell that? That's what fresh does.")
		assert.Contains(t, msg.Text, "Keep the bag sealed, out of the sun, not in the fridge.")
		assert.Contains(t, msg.Text, "Swap it before your next bag: https://example.com/account/subscriptions")
		assert.Contains(t, msg.Text, "Hit reply and tell us what you think. We read every one.")
		assert.Contains(t, msg.Text, "Kagen\nRockabilly Roasting Co.")
		assert.NotNil(t, firstDeliveryMark(t, order.ID))
	})

	t.Run("a failed send gives the mark back for the retry", func(t *testing.T) {
		svc := newMemberEmailOrderService(t, &failingSender{})
		order, customer := committedSignupOrder(t, domain.FulfillmentStatusDelivered)

		require.Error(t, svc.SendFirstDeliveryEmail(ctx, testPool, order.ID, customer.ID))
		assert.Nil(t, firstDeliveryMark(t, order.ID))
	})

	t.Run("nothing for an order that never went out", func(t *testing.T) {
		sender := email.NewTestSender()
		svc := newMemberEmailOrderService(t, sender)
		order, customer := committedSignupOrder(t, domain.FulfillmentStatusUnfulfilled)

		require.NoError(t, svc.SendFirstDeliveryEmail(ctx, testPool, order.ID, customer.ID))
		assert.Empty(t, sender.Sent)
		assert.Nil(t, firstDeliveryMark(t, order.ID))
	})
}

func TestShipOrderQueuesFirstDelivery(t *testing.T) {
	ctx := context.Background()

	t.Run("a signup order: five days after shipping", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		enq := &shipEnqueuer{fakeEnqueuer: &fakeEnqueuer{}}
		svc := newShipOrderService(enq)
		custID, shipAddrID, billID := orderFixtures(t, tx)
		order := testutil.CreateOrder(t, tx, custID, shipAddrID, billID,
			testutil.WithFulfillmentStatus(domain.FulfillmentStatusFulfilled))
		_, err := tx.Exec(ctx, `UPDATE orders SET metadata = '{"subscription_signup": true}' WHERE id = $1`, order.ID)
		require.NoError(t, err)

		before := time.Now()
		_, err = svc.ShipOrder(ctx, tx, order.ID, testutil.TestActor())
		require.NoError(t, err)

		require.Len(t, enq.firstDelivery, 1)
		assert.Equal(t, order.ID, enq.firstDelivery[0].OrderID)
		assert.WithinDuration(t, before.Add(app.FirstDeliveryFallback), enq.firstDelivery[0].At, time.Minute)
	})

	t.Run("any other order: nothing", func(t *testing.T) {
		tx := testutil.NewTestTx(t, testPool)
		enq := &shipEnqueuer{fakeEnqueuer: &fakeEnqueuer{}}
		svc := newShipOrderService(enq)
		custID, shipAddrID, billID := orderFixtures(t, tx)
		order := testutil.CreateOrder(t, tx, custID, shipAddrID, billID,
			testutil.WithFulfillmentStatus(domain.FulfillmentStatusFulfilled))

		_, err := svc.ShipOrder(ctx, tx, order.ID, testutil.TestActor())
		require.NoError(t, err)
		assert.Empty(t, enq.firstDelivery)
	})
}
