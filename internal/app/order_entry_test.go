package app_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// confirmEnqueuer records which orders a confirmation was asked for.
type confirmEnqueuer struct {
	fakeEnqueuer
	confirmed []uuid.UUID
}

func (e *confirmEnqueuer) EnqueueOrderConfirm(_ context.Context, _ pgx.Tx, orderID, _ uuid.UUID) error {
	e.confirmed = append(e.confirmed, orderID)
	return nil
}

func newEntryService(enq app.JobEnqueuer) *app.OrderEntryService {
	customers := app.NewCustomerService(store.NewCustomerStore(), audit.NewAuditWriter(), metrics.NewRegistry())
	return app.NewOrderEntryService(newRevisionService(enq), customers, store.NewShippingStore(), time.UTC)
}

// entryFixture is the revision fixture's catalog, with its customer approved
// for wholesale, 10% tax in Washington, $8 shipping and local ZIP 99352.
type entryFixture struct {
	revisionFixture
	address uuid.UUID
}

func newEntryFixture(t *testing.T, tx pgx.Tx) entryFixture {
	t.Helper()
	ctx := context.Background()
	f := newRevisionFixture(t, tx)
	_, err := tx.Exec(ctx, `UPDATE customers SET account_type = 'wholesale', wholesale_status = 'approved' WHERE id = $1`, f.customer)
	require.NoError(t, err)
	_, err = store.NewSettingsStore().UpdateTaxConfig(ctx, tx, store.UpdateTaxConfigParams{Mode: domain.TaxModeFlatRate, Rate: 0.10, Label: "Tax"})
	require.NoError(t, err)
	shipping := store.NewShippingStore()
	cfg, err := shipping.GetConfig(ctx, tx)
	require.NoError(t, err)
	cfg.FlatRateCents = 800
	cfg.FreeShippingThreshold = nil
	cfg.LocalDeliveryEnabled = true
	cfg.LocalZipCodes = []string{"99352"}
	cfg.LocalDeliveryWeekdays = []time.Weekday{time.Monday, time.Thursday}
	cfg.OriginStreet1, cfg.OriginCity, cfg.OriginState, cfg.OriginZip, cfg.OriginCountry = "1 Shop St", "Richland", "WA", "99352", "US"
	require.NoError(t, shipping.UpdateConfig(ctx, tx, *cfg))
	addr := testutil.CreateAddress(t, tx, f.customer)
	return entryFixture{revisionFixture: f, address: addr.ID}
}

// retailEntry is a shipped retail order of two bags for the fixture customer.
func (f entryFixture) retailEntry() app.OrderEntry {
	return app.OrderEntry{
		Ref:        app.NewOrderEntryRef(),
		CustomerID: &f.customer,
		Channel:    domain.OrderChannelRetail,
		Method:     domain.ShippingMethodShipped,
		AddressID:  &f.address,
		Lines:      []app.OrderEntryLine{{VariantID: f.c9Retail, Quantity: 2}},
	}
}

func (f entryFixture) wholesaleEntry() app.OrderEntry {
	e := f.retailEntry()
	e.Channel = domain.OrderChannelWholesale
	e.Lines = []app.OrderEntryLine{{VariantID: f.c9Large, Quantity: 2}}
	return e
}

func saveEntry(t *testing.T, tx pgx.Tx, svc *app.OrderEntryService, e app.OrderEntry) *domain.Order {
	t.Helper()
	ctx := context.Background()
	plan, err := svc.PlanEntry(ctx, tx, e)
	require.NoError(t, err)
	created, err := svc.CreateEntry(ctx, tx, e, plan.Fingerprint, testutil.TestActor())
	require.NoError(t, err)
	o, err := store.NewOrderStore(nil).GetOrderByIDAsStaff(ctx, tx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, plan.Total, o.Total)
	return o
}

func TestOrderEntry_RetailUnpaid(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)
	enq := &confirmEnqueuer{}
	svc := newEntryService(enq)

	e := f.retailEntry()
	e.Notes = "Leave at the back door"
	o := saveEntry(t, tx, svc, e)

	assert.Equal(t, "ORD-"+e.Ref, o.Number)
	assert.Equal(t, 3600, o.Subtotal, "base price")
	assert.Equal(t, 800, o.ShippingTotal)
	assert.Zero(t, o.TaxTotal, "shipped out of state")
	assert.Equal(t, 4400, o.Total)
	assert.Equal(t, domain.PaymentStatusAwaiting, o.PaymentStatus)
	assert.Equal(t, domain.OrderStatusConfirmed, o.Status, "a pending order would be swept up as an abandoned checkout")
	assert.True(t, o.EnteredByStaff())
	assert.True(t, o.ManuallyPayable())
	require.NotNil(t, o.Notes)
	assert.Equal(t, "Leave at the back door", *o.Notes)
	assert.Empty(t, enq.confirmed, "no email unless asked")

	lines, err := store.NewOrderStore(nil).ListLineItems(ctx, tx, o.ID)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	assert.Equal(t, 1800, lines[0].UnitPrice)
	assert.Equal(t, audit.AuditOrderCreated, testutil.LastAuditEntry(t, tx, "order", o.ID).Action)
}

func TestOrderEntry_TypedAmountsWin(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)

	e := f.retailEntry()
	price, shipping, discount, taxed := 1500, 0, 500, 123
	e.Lines[0].UnitPrice = &price
	e.Shipping, e.Discount, e.Tax = &shipping, &discount, &taxed
	e.Paid, e.StripePaymentIntentID = true, "pi_phone"
	o := saveEntry(t, tx, newEntryService(nil), e)

	assert.Equal(t, 3000, o.Subtotal)
	assert.Equal(t, 500, o.DiscountTotal)
	assert.Zero(t, o.ShippingTotal)
	assert.Equal(t, 123, o.TaxTotal)
	assert.Equal(t, 2623, o.Total)
	assert.Equal(t, domain.PaymentStatusCaptured, o.PaymentStatus)
	require.NotNil(t, o.StripePaymentIntentID)
	assert.Equal(t, "pi_phone", *o.StripePaymentIntentID)

	again := f.retailEntry()
	again.Paid, again.StripePaymentIntentID = true, "pi_phone"
	plan, err := newEntryService(nil).PlanEntry(context.Background(), tx, again)
	require.NoError(t, err)
	_, err = newEntryService(nil).CreateEntry(context.Background(), tx, again, plan.Fingerprint, testutil.TestActor())
	assert.ErrorIs(t, err, app.ErrOrderEntryPayment, "one payment pays for one order")
}

func TestOrderEntry_WholesaleOnTerms(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)
	enq := &confirmEnqueuer{}

	e := f.wholesaleEntry()
	e.PONumber = "PO-7"
	e.Notify = true
	o := saveEntry(t, tx, newEntryService(enq), e)

	assert.True(t, strings.HasPrefix(o.Number, "WO-"))
	assert.Equal(t, domain.OrderChannelWholesale, o.Channel)
	assert.Equal(t, 12500, o.Subtotal, "the account's price list")
	assert.Zero(t, o.ShippingTotal)
	assert.Equal(t, domain.PaymentStatusPendingInvoice, o.PaymentStatus)
	assert.Equal(t, []uuid.UUID{o.ID}, enq.confirmed)
	var po *string
	require.NoError(t, tx.QueryRow(ctx, `SELECT customer_po_number FROM orders WHERE id = $1`, o.ID).Scan(&po))
	require.NotNil(t, po)
	assert.Equal(t, "PO-7", *po)
}

func TestOrderEntry_NewCustomerPicksUpAtTheShop(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)
	svc := newEntryService(nil)

	e := f.retailEntry()
	e.CustomerID, e.AddressID = nil, nil
	e.Email, e.FirstName, e.LastName = "Walk-In@Example.com", "Walk", "In"
	e.Method, e.ShopAddress = domain.ShippingMethodPickup, true
	o := saveEntry(t, tx, svc, e)

	assert.Zero(t, o.ShippingTotal)
	assert.Equal(t, 360, o.TaxTotal, "taxed where it is picked up")
	c, err := store.NewCustomerStore().GetByEmail(ctx, tx, "walk-in@example.com")
	require.NoError(t, err)
	assert.Equal(t, c.ID, *o.CustomerID)
	book, err := store.NewCustomerStore().ListAddresses(ctx, tx, c.ID)
	require.NoError(t, err)
	assert.Empty(t, book, "the shop's address is not the customer's")

	// A second save of the same form finds the first, though the email now
	// belongs to a customer.
	_, err = svc.CreateEntry(ctx, tx, e, "anything", testutil.TestActor())
	assert.ErrorIs(t, err, app.ErrOrderEntryDuplicate)

	e.Ref = app.NewOrderEntryRef()
	_, err = svc.PlanEntry(ctx, tx, e)
	assert.ErrorIs(t, err, app.ErrOrderEntryCustomerExists)
}

func TestOrderEntry_LocalDelivery(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)
	svc := newEntryService(nil)

	e := f.retailEntry()
	e.Method = domain.ShippingMethodLocalDelivery
	_, err := svc.PlanEntry(ctx, tx, e)
	assert.ErrorIs(t, err, app.ErrFulfillmentUnavailable, "the saved address is out of the area")

	e.AddressID = nil
	e.NewAddress = store.CreateAddressParams{Line1: "2 River Rd", City: "Richland", State: "wa", PostalCode: "99352"}
	o := saveEntry(t, tx, svc, e)
	assert.Equal(t, domain.ShippingMethodLocalDelivery, o.ShippingMethod)
	var run *time.Time
	require.NoError(t, tx.QueryRow(ctx, `SELECT delivery_run_date FROM orders WHERE id = $1`, o.ID).Scan(&run))
	assert.NotNil(t, run, "it has to land on a route")
	addr, err := store.NewCustomerStore().GetAddress(ctx, tx, o.ShippingAddressID, f.customer)
	require.NoError(t, err, "a new address joins the customer's book")
	assert.Equal(t, "WA", addr.State)
	assert.Equal(t, "Test", addr.FirstName, "the customer's name when none was typed")
}

func TestOrderEntry_SaveNeedsTheReviewedOrder(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)
	svc := newEntryService(nil)

	e := f.retailEntry()
	plan, err := svc.PlanEntry(ctx, tx, e)
	require.NoError(t, err)

	changed := e
	changed.Paid = true
	_, err = svc.CreateEntry(ctx, tx, changed, plan.Fingerprint, testutil.TestActor())
	assert.ErrorIs(t, err, app.ErrOrderEntryStale)

	noted := e
	noted.Notes = "typed after the review"
	_, err = svc.CreateEntry(ctx, tx, noted, plan.Fingerprint, testutil.TestActor())
	assert.NoError(t, err)
}

func TestOrderEntry_Refusals(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)
	svc := newEntryService(nil)
	stranger := testutil.CreateCustomer(t, tx)
	theirs := testutil.CreateAddress(t, tx, stranger.ID)
	ten, negative, huge, tooMuch := 10, -1, 1_000_001, 999_999

	cases := map[string]struct {
		change func(e *app.OrderEntry)
		want   error
	}{
		"no lines":                    {func(e *app.OrderEntry) { e.Lines = nil }, app.ErrCartEmpty},
		"no quantity":                 {func(e *app.OrderEntry) { e.Lines[0].Quantity = 0 }, app.ErrOrderRevisionQuantity},
		"the same item twice":         {func(e *app.OrderEntry) { e.Lines = append(e.Lines, e.Lines[0]) }, app.ErrOrderRevisionDuplicate},
		"a price below zero":          {func(e *app.OrderEntry) { e.Lines[0].UnitPrice = &negative }, app.ErrOrderAmount},
		"a price past the limit":      {func(e *app.OrderEntry) { e.Lines[0].UnitPrice = &huge }, app.ErrOrderAmount},
		"a discount past the items":   {func(e *app.OrderEntry) { e.Discount = &tooMuch }, app.ErrOrderDiscountTooBig},
		"someone else's address":      {func(e *app.OrderEntry) { e.AddressID = &theirs.ID }, app.ErrAddressNotFound},
		"no address":                  {func(e *app.OrderEntry) { e.AddressID = nil }, app.ErrOrderEntryNoAddress},
		"the shop's address, shipped": {func(e *app.OrderEntry) { e.AddressID, e.ShopAddress = nil, true }, app.ErrOrderEntryNoAddress},
		"no customer":                 {func(e *app.OrderEntry) { e.CustomerID = nil }, app.ErrOrderEntryCustomer},
		"wholesale for a retail customer": {func(e *app.OrderEntry) {
			e.CustomerID, e.AddressID, e.Channel = &stranger.ID, &theirs.ID, domain.OrderChannelWholesale
		}, app.ErrOrderEntryNotWholesale},
		"a retail-only size on wholesale": {func(e *app.OrderEntry) { e.Channel = domain.OrderChannelWholesale }, app.ErrOrderRevisionVariant},
		"a wholesale discount": {func(e *app.OrderEntry) {
			*e = f.wholesaleEntry()
			e.Discount = &ten
		}, app.ErrOrderDiscountWholesale},
		"typed tax on wholesale": {func(e *app.OrderEntry) {
			*e = f.wholesaleEntry()
			e.Tax = &ten
		}, app.ErrOrderEntryTaxWholesale},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := f.retailEntry()
			tc.change(&e)
			_, err := svc.PlanEntry(ctx, tx, e)
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

// An unpaid order staff typed in can be edited and then marked paid.
func TestOrderEntry_EditThenMarkPaid(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newEntryFixture(t, tx)
	o := saveEntry(t, tx, newEntryService(nil), f.retailEntry())
	lines, err := store.NewOrderStore(nil).ListLineItems(ctx, tx, o.ID)
	require.NoError(t, err)

	rev := newRevisionService(nil)
	price, shipping, discount := 1700, 500, 200
	line := keep(lines[0].ID, f.c9Retail, 2)
	line.UnitPrice = &price
	money := app.RevisionMoney{Shipping: &shipping, Discount: &discount}
	plan, err := rev.PlanRevision(ctx, tx, o.ID, money, []app.OrderLineRevision{line})
	require.NoError(t, err)
	_, err = rev.ApplyRevision(ctx, tx, o.ID, money, []app.OrderLineRevision{line}, plan.Fingerprint, false, testutil.TestActor())
	require.NoError(t, err)

	enq := &fakeEnqueuer{}
	svc, orders := newReconcileService(enq)
	o, err = orders.GetOrderByIDAsStaff(ctx, tx, o.ID)
	require.NoError(t, err)
	assert.Equal(t, 3400, o.Subtotal)
	assert.Equal(t, 500, o.ShippingTotal)
	assert.Equal(t, 200, o.DiscountTotal)
	assert.Equal(t, 3700, o.Total)

	_, err = svc.MarkWholesaleOrderPaid(ctx, tx, o.ID, false, "1001", testutil.TestActor())
	assert.ErrorIs(t, err, app.ErrOrderNotPayable, "a retail order has no invoice to cite")
	_, err = svc.MarkWholesaleOrderPaid(ctx, tx, o.ID, true, "", testutil.TestActor())
	require.NoError(t, err)
	assert.Empty(t, enq.paid, "the invoice-paid email is for wholesale")

	_, err = rev.PlanRevision(ctx, tx, o.ID, money, []app.OrderLineRevision{line})
	assert.ErrorIs(t, err, app.ErrOrderNotRevisable, "paid orders are fixed")
}
