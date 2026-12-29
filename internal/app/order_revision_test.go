package app_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// revisionFixture is the case that prompted the feature: a wholesale order
// for ten 3lb bags that should have been ten 5lb bags, sitting next to a line
// nobody wants to touch.
type revisionFixture struct {
	order    *domain.Order
	customer uuid.UUID
	// cloud9 3lb and 5lb whole bean, plus a retail-only 12oz the wholesale
	// channel must not offer.
	c9Small, c9Large, c9Retail uuid.UUID
	// cas is the untouched second line's variant.
	cas uuid.UUID
	// rev is a third product, used to add a line.
	rev uuid.UUID
	// lines
	c9Line, casLine uuid.UUID
	list            uuid.UUID
}

func newRevisionFixture(t *testing.T, tx pgx.Tx, opts ...testutil.OrderOption) revisionFixture {
	t.Helper()
	ctx := context.Background()
	list := testutil.CreatePriceList(t, tx)
	customer := testutil.CreateCustomer(t, tx, testutil.WithPriceList(list.ID))
	ship := testutil.CreateAddress(t, tx, customer.ID)

	c9 := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Cloud 9"))
	small := testutil.CreateVariant(t, tx, c9.ID, testutil.WithSKU("C9-3LB-WB"))
	large := testutil.CreateVariant(t, tx, c9.ID, testutil.WithSKU("C9-5LB-WB"))
	retail := testutil.CreateVariant(t, tx, c9.ID, testutil.WithSKU("C9-12O-WB"), testutil.WithChannelAvailability(true, false))
	cas := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Cascade"))
	casV := testutil.CreateVariant(t, tx, cas.ID, testutil.WithSKU("CAS-5LB-WB"))
	rev := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Rev It Up"))
	revV := testutil.CreateVariant(t, tx, rev.ID, testutil.WithSKU("RIU-5LB-ESP"))

	for _, v := range []struct {
		id         uuid.UUID
		base, list int
	}{
		{small.ID, 6480, 3750},
		{large.ID, 9600, 6250},
		{retail.ID, 1800, 1800},
		{casV.ID, 9600, 6750},
		{revV.ID, 9600, 6250},
	} {
		testutil.SetBasePriceForVariant(t, tx, v.id, v.base, "USD")
		testutil.CreatePriceListPrice(t, tx, list.ID, v.id, v.list, "USD")
	}

	base := []testutil.OrderOption{
		testutil.WithOrderChannel(domain.OrderChannelWholesale),
		testutil.WithOrderStatus(domain.OrderStatusConfirmed),
		testutil.WithPaymentStatus(domain.PaymentStatusPendingInvoice),
		testutil.WithShippingMethod(domain.ShippingMethodPickup),
		testutil.WithOrderTotals(44250, 0, 0, 0, 44250),
	}
	order := testutil.CreateOrder(t, tx, customer.ID, ship.ID, ship.ID, append(base, opts...)...)

	orders := store.NewOrderStore(nil)
	c9Line, err := orders.CreateLineItem(ctx, tx, store.CreateLineItemParams{
		OrderID: order.ID, VariantID: small.ID, Quantity: 10, UnitPrice: 3750, Subtotal: 37500, Total: 37500,
	})
	require.NoError(t, err)
	casLine, err := orders.CreateLineItem(ctx, tx, store.CreateLineItemParams{
		OrderID: order.ID, VariantID: casV.ID, Quantity: 1, UnitPrice: 6750, Subtotal: 6750, Total: 6750,
	})
	require.NoError(t, err)

	return revisionFixture{
		order: order, customer: customer.ID,
		c9Small: small.ID, c9Large: large.ID, c9Retail: retail.ID,
		cas: casV.ID, rev: revV.ID,
		c9Line: c9Line.ID, casLine: casLine.ID, list: list.ID,
	}
}

// keep returns the revision row that leaves a line as it is.
func keep(lineID, variantID uuid.UUID, qty int) app.OrderLineRevision {
	id := lineID
	return app.OrderLineRevision{LineItemID: &id, VariantID: variantID, Quantity: qty}
}

// planLine finds a line in a plan by its line item id, or the added line for
// a variant when id is nil. Line order follows the order's own listing, which
// is by id, so tests must not assume positions.
func planLine(t *testing.T, plan *app.LineRevisionPlan, id *uuid.UUID, variantID uuid.UUID) app.RevisedLine {
	t.Helper()
	for _, l := range plan.Lines {
		if id != nil && l.LineItemID != nil && *l.LineItemID == *id {
			return l
		}
		if id == nil && l.LineItemID == nil && l.VariantID == variantID {
			return l
		}
	}
	t.Fatalf("line not in plan")
	return app.RevisedLine{}
}

func newRevisionService(enq app.JobEnqueuer) *app.OrderRevisionService {
	customers := store.NewCustomerStore()
	pricing := app.NewPricingService(store.NewPricingStore(), customers)
	svc := app.NewOrderRevisionService(store.NewOrderStore(nil), customers, store.NewCatalogStore(),
		store.NewSettingsStore(), store.NewInvoiceStore(), pricing, audit.NewAuditWriter())
	if enq != nil {
		svc = svc.WithEnqueuer(enq)
	}
	return svc
}

func TestOrderRevision_SwapSizeRepricesFromPriceList(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	enq := &fakeEnqueuer{}
	svc := newRevisionService(enq)

	revs := []app.OrderLineRevision{
		keep(f.c9Line, f.c9Large, 10),
		keep(f.casLine, f.cas, 1),
	}
	plan, err := svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, revs)
	require.NoError(t, err)
	require.Len(t, plan.Lines, 2)
	c9 := planLine(t, plan, &f.c9Line, uuid.Nil)
	assert.Equal(t, app.LineChanged, c9.Change)
	assert.Equal(t, 6250, c9.UnitPrice, "priced from the customer's list, not the base price")
	assert.Equal(t, 62500, c9.Total)
	assert.Equal(t, "C9-5LB-WB", c9.SKU)
	assert.Equal(t, app.LineUnchanged, planLine(t, plan, &f.casLine, uuid.Nil).Change)
	assert.Equal(t, 69250, plan.Subtotal)
	assert.Equal(t, 69250, plan.Total)

	// Planning writes nothing.
	line, err := store.NewOrderStore(nil).GetLineItem(ctx, tx, f.c9Line)
	require.NoError(t, err)
	assert.Equal(t, f.c9Small, line.VariantID)

	saved, err := svc.ApplyRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, revs, plan.Fingerprint, false, testutil.TestActor())
	require.NoError(t, err)
	assert.Equal(t, 69250, saved.Total)

	order, err := store.NewOrderStore(nil).GetOrderByIDAsStaff(ctx, tx, f.order.ID)
	require.NoError(t, err)
	assert.Equal(t, 69250, order.Subtotal)
	assert.Equal(t, 69250, order.Total)

	lines, err := store.NewOrderStore(nil).ListLineItems(ctx, tx, f.order.ID)
	require.NoError(t, err)
	byID := map[uuid.UUID]domain.LineItem{}
	for _, l := range lines {
		byID[l.ID] = l
	}
	assert.Equal(t, f.c9Large, byID[f.c9Line].VariantID)
	assert.Equal(t, 6250, byID[f.c9Line].UnitPrice)
	assert.Equal(t, 62500, byID[f.c9Line].Total)
	assert.Equal(t, 6750, byID[f.casLine].UnitPrice)

	entry := testutil.LastAuditEntry(t, tx, "order", f.order.ID)
	assert.Equal(t, audit.AuditOrderLinesRevised, entry.Action)
	assert.Empty(t, enq.updated, "no email unless asked")
}

func TestOrderRevision_QuantityAddRemoveAndNotify(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	enq := &fakeEnqueuer{}
	svc := newRevisionService(enq)

	revs := []app.OrderLineRevision{
		keep(f.c9Line, f.c9Small, 12),
		{LineItemID: &f.casLine, VariantID: f.cas, Remove: true},
		{VariantID: f.rev, Quantity: 2},
	}
	plan, err := svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, revs)
	require.NoError(t, err)
	require.Len(t, plan.Lines, 3)
	c9 := planLine(t, plan, &f.c9Line, uuid.Nil)
	assert.Equal(t, app.LineChanged, c9.Change)
	assert.Equal(t, 45000, c9.Total)
	assert.Equal(t, app.LineRemoved, planLine(t, plan, &f.casLine, uuid.Nil).Change)
	added := planLine(t, plan, nil, f.rev)
	assert.Equal(t, app.LineAdded, added.Change)
	assert.Equal(t, 12500, added.Total)
	assert.Equal(t, 57500, plan.Total, "removed line is out of the total")

	_, err = svc.ApplyRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, revs, plan.Fingerprint, true, testutil.TestActor())
	require.NoError(t, err)

	lines, err := store.NewOrderStore(nil).ListLineItems(ctx, tx, f.order.ID)
	require.NoError(t, err)
	require.Len(t, lines, 2)
	assert.Equal(t, []uuid.UUID{f.order.ID}, enq.updated, "customer emailed once")
}

func TestOrderRevision_UntouchedLineKeepsItsPrice(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	svc := newRevisionService(nil)

	// The list moves after the order was placed.
	_, err := tx.Exec(ctx, `UPDATE prices SET amount = 9999 WHERE price_list_id = $1`, f.list)
	require.NoError(t, err)

	plan, err := svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
		keep(f.c9Line, f.c9Small, 10),
		keep(f.casLine, f.cas, 1),
	})
	require.NoError(t, err)
	assert.Equal(t, 3750, planLine(t, plan, &f.c9Line, uuid.Nil).UnitPrice)
	assert.Equal(t, 6750, planLine(t, plan, &f.casLine, uuid.Nil).UnitPrice)
	assert.False(t, plan.HasChanges())

	_, err = svc.ApplyRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
		keep(f.c9Line, f.c9Small, 10),
		keep(f.casLine, f.cas, 1),
	}, plan.Fingerprint, false, testutil.TestActor())
	assert.ErrorIs(t, err, app.ErrOrderRevisionNoChange)
}

func TestOrderRevision_StaleFingerprintRefused(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	svc := newRevisionService(nil)

	reviewed, err := svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
		keep(f.c9Line, f.c9Large, 10),
		keep(f.casLine, f.cas, 1),
	})
	require.NoError(t, err)

	// Staff change the form after reviewing and press Save.
	_, err = svc.ApplyRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
		keep(f.c9Line, f.c9Large, 20),
		keep(f.casLine, f.cas, 1),
	}, reviewed.Fingerprint, false, testutil.TestActor())
	assert.ErrorIs(t, err, app.ErrOrderRevisionStale)

	// The price moves between review and save.
	_, err = tx.Exec(ctx, `UPDATE prices SET amount = 7000 WHERE price_list_id = $1`, f.list)
	require.NoError(t, err)
	_, err = svc.ApplyRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
		keep(f.c9Line, f.c9Large, 10),
		keep(f.casLine, f.cas, 1),
	}, reviewed.Fingerprint, false, testutil.TestActor())
	assert.ErrorIs(t, err, app.ErrOrderRevisionStale)
}

func TestOrderRevision_RefusesBadProposals(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	svc := newRevisionService(nil)

	cases := []struct {
		name string
		revs []app.OrderLineRevision
		want error
	}{
		{"duplicate variant", []app.OrderLineRevision{
			keep(f.c9Line, f.c9Small, 10), keep(f.casLine, f.cas, 1), {VariantID: f.cas, Quantity: 1},
		}, app.ErrOrderRevisionDuplicate},
		{"removing every line", []app.OrderLineRevision{
			{LineItemID: &f.c9Line, Remove: true}, {LineItemID: &f.casLine, Remove: true},
		}, app.ErrOrderRevisionEmpty},
		{"zero quantity", []app.OrderLineRevision{
			keep(f.c9Line, f.c9Small, 0), keep(f.casLine, f.cas, 1),
		}, app.ErrOrderRevisionQuantity},
		{"retail-only variant", []app.OrderLineRevision{
			keep(f.c9Line, f.c9Retail, 10), keep(f.casLine, f.cas, 1),
		}, app.ErrOrderRevisionVariant},
		{"a line left out", []app.OrderLineRevision{
			keep(f.c9Line, f.c9Small, 10),
		}, app.ErrOrderRevisionStale},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, tc.revs)
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

func TestOrderRevision_PrivateProductOfAnotherCustomerRefused(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	svc := newRevisionService(nil)

	other := testutil.CreateCustomer(t, tx)
	private := testutil.CreateProduct(t, tx, testutil.WithProductVisibility(domain.ProductVisibilityPrivate))
	pv := testutil.CreateVariant(t, tx, private.ID)
	testutil.SetBasePriceForVariant(t, tx, pv.ID, 5000, "USD")
	testutil.AddProductCustomerVisibility(t, tx, private.ID, other.ID)

	_, err := svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
		keep(f.c9Line, f.c9Small, 10), keep(f.casLine, f.cas, 1), {VariantID: pv.ID, Quantity: 1},
	})
	assert.ErrorIs(t, err, app.ErrOrderRevisionVariant)

	// Granted to this customer, it is offered.
	testutil.AddProductCustomerVisibility(t, tx, private.ID, f.customer)
	_, err = svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
		keep(f.c9Line, f.c9Small, 10), keep(f.casLine, f.cas, 1), {VariantID: pv.ID, Quantity: 1},
	})
	assert.NoError(t, err)
}

func TestOrderRevision_OnlyWhileNoMoneyHasMoved(t *testing.T) {
	ctx := context.Background()
	svc := newRevisionService(nil)

	cases := []struct {
		name  string
		opts  []testutil.OrderOption
		after func(t *testing.T, tx pgx.Tx, orderID uuid.UUID)
	}{
		{name: "paid retail", opts: []testutil.OrderOption{
			testutil.WithOrderChannel(domain.OrderChannelRetail), testutil.WithPaymentStatus(domain.PaymentStatusCaptured),
		}},
		{name: "unpaid storefront order", opts: []testutil.OrderOption{
			testutil.WithOrderChannel(domain.OrderChannelRetail), testutil.WithPaymentStatus(domain.PaymentStatusAwaiting),
		}},
		{name: "wholesale with a discount", opts: []testutil.OrderOption{
			testutil.WithOrderTotals(44250, 1000, 0, 0, 43250),
		}},
		{name: "packed", opts: []testutil.OrderOption{
			testutil.WithFulfillmentStatus(domain.FulfillmentStatusFulfilled),
		}},
		{name: "cancelled", opts: []testutil.OrderOption{
			testutil.WithOrderStatus(domain.OrderStatusCancelled),
		}},
		{name: "invoiced status", opts: []testutil.OrderOption{
			testutil.WithPaymentStatus(domain.PaymentStatusInvoiced),
		}},
		{name: "QuickBooks invoice exists", after: func(t *testing.T, tx pgx.Tx, orderID uuid.UUID) {
			require.NoError(t, store.NewOrderStore(nil).SetQBInvoice(ctx, tx, orderID, "123", "1001"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := testutil.NewTestTx(t, testPool)
			f := newRevisionFixture(t, tx, tc.opts...)
			if tc.after != nil {
				tc.after(t, tx, f.order.ID)
			}
			_, err := svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{}, []app.OrderLineRevision{
				keep(f.c9Line, f.c9Large, 10), keep(f.casLine, f.cas, 1),
			})
			assert.ErrorIs(t, err, app.ErrOrderNotRevisable)
		})
	}
}

func TestOrderRevision_CatalogOffersOnlyWholesaleVariants(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	svc := newRevisionService(nil)

	products, err := svc.RevisionCatalog(ctx, tx, f.order.ID)
	require.NoError(t, err)
	offered := map[uuid.UUID]int{}
	for _, p := range products {
		for _, v := range p.Variants {
			offered[v.ID] = v.UnitPrice
		}
	}
	assert.Equal(t, 6250, offered[f.c9Large], "customer's list price")
	assert.NotContains(t, offered, f.c9Retail)
}

func TestOrderRevision_TypedPriceAndShipping(t *testing.T) {
	ctx := context.Background()
	tx := testutil.NewTestTx(t, testPool)
	f := newRevisionFixture(t, tx)
	svc := newRevisionService(nil)

	price, shipping := 3500, 1200
	c9 := keep(f.c9Line, f.c9Small, 10)
	c9.UnitPrice = &price
	revs := []app.OrderLineRevision{c9, keep(f.casLine, f.cas, 1)}
	money := app.RevisionMoney{Shipping: &shipping}
	plan, err := svc.PlanRevision(ctx, tx, f.order.ID, money, revs)
	require.NoError(t, err)
	assert.Equal(t, app.LineChanged, planLine(t, plan, &f.c9Line, uuid.Nil).Change)
	assert.Equal(t, 41750, plan.Subtotal)
	assert.Equal(t, 42950, plan.Total)

	// Shipping alone is a change worth saving.
	same := []app.OrderLineRevision{keep(f.c9Line, f.c9Small, 10), keep(f.casLine, f.cas, 1)}
	only, err := svc.PlanRevision(ctx, tx, f.order.ID, money, same)
	require.NoError(t, err)
	assert.True(t, only.HasChanges())
	assert.NotEqual(t, plan.Fingerprint, only.Fingerprint)

	discount := 100
	_, err = svc.PlanRevision(ctx, tx, f.order.ID, app.RevisionMoney{Discount: &discount}, same)
	assert.ErrorIs(t, err, app.ErrOrderDiscountWholesale)
}
