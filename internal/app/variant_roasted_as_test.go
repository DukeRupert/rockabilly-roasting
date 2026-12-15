package app_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/testutil"
)

func TestSetVariantRoastedAs(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := t.Context()
	svc := newCatalogService()
	actor := testutil.TestActor()

	coffee := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Chop Top"))
	bags := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Retail 12oz Bags"))
	bag := testutil.CreateVariant(t, tx, bags.ID)

	t.Run("links, audits, and clears", func(t *testing.T) {
		require.NoError(t, svc.SetVariantRoastedAs(ctx, tx, bags.ID, bag.ID, &coffee.ID, actor))
		links, err := svc.ListVariantRoastedAs(ctx, tx, bags.ID)
		require.NoError(t, err)
		assert.Equal(t, map[uuid.UUID]uuid.UUID{bag.ID: coffee.ID}, links)

		var n int
		require.NoError(t, tx.QueryRow(ctx,
			`SELECT count(*) FROM audit_log WHERE action = 'variant.roasted_as_updated' AND resource_id = $1`,
			bag.ID).Scan(&n))
		assert.Equal(t, 1, n)

		require.NoError(t, svc.SetVariantRoastedAs(ctx, tx, bags.ID, bag.ID, nil, actor))
		links, err = svc.ListVariantRoastedAs(ctx, tx, bags.ID)
		require.NoError(t, err)
		assert.Empty(t, links)
	})

	t.Run("refuses its own product", func(t *testing.T) {
		err := svc.SetVariantRoastedAs(ctx, tx, bags.ID, bag.ID, &bags.ID, actor)
		assert.ErrorIs(t, err, app.ErrRoastedAsSelf)
	})

	t.Run("refuses an archived coffee", func(t *testing.T) {
		old := testutil.CreateProduct(t, tx, testutil.WithProductStatus(domain.ProductStatusArchived))
		err := svc.SetVariantRoastedAs(ctx, tx, bags.ID, bag.ID, &old.ID, actor)
		assert.ErrorIs(t, err, app.ErrRoastedAsArchived)
	})

	t.Run("refuses a coffee that does not exist", func(t *testing.T) {
		missing := uuid.New()
		err := svc.SetVariantRoastedAs(ctx, tx, bags.ID, bag.ID, &missing, actor)
		assert.ErrorIs(t, err, app.ErrProductNotFound)
	})

	t.Run("refuses a variant of another product", func(t *testing.T) {
		err := svc.SetVariantRoastedAs(ctx, tx, coffee.ID, bag.ID, &coffee.ID, actor)
		assert.ErrorIs(t, err, app.ErrVariantNotFound)
	})
}
