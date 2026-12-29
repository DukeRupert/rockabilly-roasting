package app_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/testutil"
)

func addressRowExists(t *testing.T, tx pgx.Tx, id uuid.UUID) bool {
	t.Helper()
	var ok bool
	require.NoError(t, tx.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM addresses WHERE id = $1)`, id).Scan(&ok))
	return ok
}

func TestDeleteAddress_UnusedIsReallyDeleted(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	c := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, c.ID)

	require.NoError(t, newCustomerService().DeleteAddress(context.Background(), tx, addr.ID, c.ID, testActor(c.ID)))
	assert.False(t, addressRowExists(t, tx, addr.ID))
}

// An address on a past order cannot be deleted, because the order still says
// where it went. The customer loses it everywhere; the order keeps it.
func TestDeleteAddress_OnPastOrderIsHiddenAndOrderKeepsIt(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := context.Background()
	svc := newCustomerService()
	c := testutil.CreateCustomer(t, tx)
	used, err := svc.CreateAddress(ctx, tx, pocatello(c.ID), testActor(c.ID))
	require.NoError(t, err)
	other := testutil.CreateAddress(t, tx, c.ID)
	order := testutil.CreateOrder(t, tx, c.ID, used.ID, used.ID)

	require.NoError(t, svc.DeleteAddress(ctx, tx, used.ID, c.ID, testActor(c.ID)))

	list, err := svc.ListAddresses(ctx, tx, c.ID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, other.ID, list[0].ID)

	n, err := svc.CountAddresses(ctx, tx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the only-address guard must not count hidden ones")

	_, err = svc.GetAddress(ctx, tx, used.ID, c.ID)
	assert.ErrorIs(t, err, app.ErrAddressNotFound, "checkout must not accept a deleted address")
	_, err = svc.UpdateAddress(ctx, tx, used.ID, c.ID, pocatello(c.ID), testActor(c.ID))
	assert.ErrorIs(t, err, app.ErrAddressNotFound, "editing it would rewrite the past order")

	// The order still resolves its ship-to.
	kept, err := svc.GetAddressByIDAsStaff(ctx, tx, order.ShippingAddressID)
	require.NoError(t, err)
	assert.Equal(t, used.Line1, kept.Line1)

	// Typing the same address again saves a fresh, visible one.
	again, err := svc.FindOrCreateAddress(ctx, tx, c.ID, pocatello(c.ID), testActor(c.ID))
	require.NoError(t, err)
	assert.NotEqual(t, used.ID, again.ID)
}

func TestDeleteAddress_HidingClearsMachineSite(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := context.Background()
	c := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, c.ID)
	testutil.CreateOrder(t, tx, c.ID, addr.ID, addr.ID)
	var machine uuid.UUID
	require.NoError(t, tx.QueryRow(ctx,
		`INSERT INTO equipment (customer_id, address_id, category, make) VALUES ($1, $2, 'grinder', 'Mahlkonig') RETURNING id`,
		c.ID, addr.ID).Scan(&machine))

	require.NoError(t, newCustomerService().DeleteAddress(ctx, tx, addr.ID, c.ID, testActor(c.ID)))

	var site *uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `SELECT address_id FROM equipment WHERE id = $1`, machine).Scan(&site))
	assert.Nil(t, site)
}

func TestDeleteAddress_RefusedWhileSubscriptionShipsThere(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := context.Background()
	svc := newCustomerService()
	c := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, c.ID)
	sub := liveSubscriptionAt(t, tx, c.ID, addr.ID)

	for _, status := range []string{"active", "paused", "past_due"} {
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET status = $2 WHERE id = $1`, sub.ID, status)
		require.NoError(t, err)
		err = svc.DeleteAddress(ctx, tx, addr.ID, c.ID, testActor(c.ID))
		require.ErrorIs(t, err, app.ErrAddressHasSubscription, status)
	}
	_, err := svc.GetAddress(ctx, tx, addr.ID, c.ID)
	require.NoError(t, err, "a refused delete leaves the address alone")

	_, err = tx.Exec(ctx, `UPDATE subscriptions SET status = 'cancelled' WHERE id = $1`, sub.ID)
	require.NoError(t, err)
	require.NoError(t, svc.DeleteAddress(ctx, tx, addr.ID, c.ID, testActor(c.ID)))
	assert.True(t, addressRowExists(t, tx, addr.ID), "the cancelled subscription still points at it")
}

func TestDeleteAddress_AnotherCustomersIsUntouched(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := context.Background()
	svc := newCustomerService()
	owner, stranger := testutil.CreateCustomer(t, tx), testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, owner.ID)
	testutil.CreateOrder(t, tx, owner.ID, addr.ID, addr.ID)

	_ = svc.DeleteAddress(ctx, tx, addr.ID, stranger.ID, testActor(stranger.ID))
	_, err := svc.GetAddress(ctx, tx, addr.ID, owner.ID)
	require.NoError(t, err)
}
