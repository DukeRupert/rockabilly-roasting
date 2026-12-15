package store_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// variantWithSKU creates a variant with a fixed SKU and weight.
func variantWithSKU(t *testing.T, tx pgx.Tx, productID uuid.UUID, sku string, grams int) *domain.Variant {
	t.Helper()
	v := testutil.CreateVariant(t, tx, productID, testutil.WithSKU(sku))
	setVariantWeight(t, tx, v.ID, grams)
	return v
}

// markWhiteLabel stamps a product the way white-label onboarding does.
func markWhiteLabel(t *testing.T, tx pgx.Tx, productID, baseID uuid.UUID) {
	t.Helper()
	_, err := tx.Exec(t.Context(),
		`UPDATE products SET metadata = jsonb_build_object('source', 'white_label_onboarding', 'base_product_id', $2::text) WHERE id = $1`,
		productID, baseID.String())
	require.NoError(t, err)
}

// The forecast counts pounds by the coffee in the bag. A Retail 12oz Bag of
// Chop Top, and a white-label label roasted from Chop Top, both belong on Chop
// Top's line, in the run rate and in the renewals alike, so the two merge.
func TestRoastForecastResolvesTheCoffeeInTheBag(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := t.Context()
	catalog := store.NewCatalogStore()
	orders := store.NewOrderStore(nil)
	subs := store.NewSubscriptionStore(nil)

	from := time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 7)
	mid := from.AddDate(0, 0, 3)

	customer := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, customer.ID)
	plan := createSubscriptionPlanFixture(t, tx)

	chopTop := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Chop Top"))
	ownBag := variantWithSKU(t, tx, chopTop.ID, "ZCT-12O-WB", 340)

	bags := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Retail 12oz Bags"))
	linked := variantWithSKU(t, tx, bags.ID, "RB-ZCT-WB", 340)
	unlinked := variantWithSKU(t, tx, bags.ID, "RB-ZXX-WB", 340)
	require.NoError(t, catalog.SetVariantRoastedAs(ctx, tx, linked.ID, chopTop.ID))

	label := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Bunker Blend"))
	labelBag := variantWithSKU(t, tx, label.ID, "BNK-12O-WB", 340)
	markWhiteLabel(t, tx, label.ID, chopTop.ID)

	wholesale := testutil.WithOrderChannel(domain.OrderChannelWholesale)
	orderWithLine(t, tx, customer.ID, addr.ID, ownBag.ID, 1, mid, `{}`)
	orderWithLine(t, tx, customer.ID, addr.ID, linked.ID, 4, mid, `{}`, wholesale)
	orderWithLine(t, tx, customer.ID, addr.ID, labelBag.ID, 2, mid, `{}`, wholesale)
	orderWithLine(t, tx, customer.ID, addr.ID, unlinked.ID, 1, mid, `{}`, wholesale)

	newSubscription(t, tx, customer.ID, addr.ID, plan.ID, linked.ID, 3, "active", mid)

	rate, err := orders.SalesRunRate(ctx, tx, from, to)
	require.NoError(t, err)
	require.Len(t, rate, 2, "Chop Top, plus the bag nobody linked")
	assert.Equal(t, chopTop.ID, rate[0].ProductID)
	assert.Equal(t, "Chop Top", rate[0].Title)
	assert.Equal(t, 6*340, rate[0].WholesaleGrams, "four linked bags and two white-label bags")
	assert.Equal(t, 340, rate[0].RetailGrams, "Chop Top's own bag")
	assert.Equal(t, "Retail 12oz Bags", rate[1].Title, "an unlinked bag stays on its own line rather than vanishing")
	assert.Equal(t, 340, rate[1].WholesaleGrams)

	renewals, err := subs.ForecastRenewals(ctx, tx, from, to)
	require.NoError(t, err)
	require.Len(t, renewals, 1)
	assert.Equal(t, chopTop.ID, renewals[0].ProductID, "same coffee as the run rate, so the two merge")
	assert.Equal(t, 3*340, renewals[0].WeightGrams)

	// Clearing the link puts the bag back on its own product.
	require.NoError(t, catalog.ClearVariantRoastedAs(ctx, tx, linked.ID))
	renewals, err = subs.ForecastRenewals(ctx, tx, from, to)
	require.NoError(t, err)
	require.Len(t, renewals, 1)
	assert.Equal(t, bags.ID, renewals[0].ProductID)
}

// migration107Backfill is the backfill statement exactly as migration 107
// ships it, so this test exercises the SQL that runs in production rather
// than a copy of it.
func migration107Backfill(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../db/migrations/107_variant_roasted_as.sql")
	require.NoError(t, err)
	src := string(raw)
	start := strings.Index(src, "WITH candidates AS")
	end := strings.Index(src, "-- +goose Down")
	require.True(t, start > 0 && end > start, "backfill statement not found in migration 107")
	return src[start:end]
}

// The backfill links RB-<CODE>-* to the one coffee whose SKUs start <CODE>-,
// and leaves anything it cannot be sure of unlinked: a code shared by two
// products, a code nobody has, an archived coffee, and white-label products,
// which reuse their base coffee's codes.
func TestVariantRoastedAsBackfill(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := t.Context()
	catalog := store.NewCatalogStore()

	chopTop := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Chop Top"))
	variantWithSKU(t, tx, chopTop.ID, "QCT-12O-WB", 340)
	variantWithSKU(t, tx, chopTop.ID, "QCT-5LB-WB", 2268)

	// A white-label label on the same code must not make QCT ambiguous.
	label := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Label"))
	variantWithSKU(t, tx, label.ID, "QCT-LABEL-WB", 340)
	markWhiteLabel(t, tx, label.ID, chopTop.ID)

	// Two live products share QAM: ambiguous.
	a := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Amb A"))
	variantWithSKU(t, tx, a.ID, "QAM-12O-WB", 340)
	b := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Amb B"))
	variantWithSKU(t, tx, b.ID, "QAM-1LB-WB", 454)

	// QOLD belongs only to an archived coffee.
	old := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Old"),
		testutil.WithProductStatus(domain.ProductStatusArchived))
	variantWithSKU(t, tx, old.ID, "QOLD-12O-WB", 340)

	bags := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Retail 12oz Bags"))
	wb := variantWithSKU(t, tx, bags.ID, "RB-QCT-WB", 340)
	dri := variantWithSKU(t, tx, bags.ID, "RB-QCT-DRI", 340)
	variantWithSKU(t, tx, bags.ID, "RB-QAM-WB", 340)
	variantWithSKU(t, tx, bags.ID, "RB-QNONE-WB", 340)
	variantWithSKU(t, tx, bags.ID, "RB-QOLD-WB", 340)

	_, err := tx.Exec(ctx, migration107Backfill(t))
	require.NoError(t, err)

	links, err := catalog.ListVariantRoastedAsByProduct(ctx, tx, bags.ID)
	require.NoError(t, err)
	assert.Equal(t, map[uuid.UUID]uuid.UUID{wb.ID: chopTop.ID, dri.ID: chopTop.ID}, links,
		"both grinds of the unambiguous code, and nothing else")

	none, err := catalog.ListVariantRoastedAsByProduct(ctx, tx, chopTop.ID)
	require.NoError(t, err)
	assert.Empty(t, none, "only RB- variants are bags")
}
