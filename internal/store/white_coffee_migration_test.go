package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/testutil"
)

// Migration 109 adds the is-white-coffee tick box to the set that holds
// is-decaf, which production made by hand in admin, and ticks it for Rev It Up
// alone.
func TestMigration109_TagsRevItUpAsWhiteCoffee(t *testing.T) {
	tx := testutil.NewTestTx(t, testPool)
	ctx := context.Background()

	rev := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Rev It Up"))
	other := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Cascadia"))
	_, err := tx.Exec(ctx, `UPDATE products SET slug = 'rev-it-up' WHERE id = $1`, rev.ID)
	require.NoError(t, err)

	var setID uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO attribute_sets (name, slug) VALUES ('Coffee Profile', 'coffee-profile-109') RETURNING id`).Scan(&setID))
	_, err = tx.Exec(ctx, `INSERT INTO attribute_keys (attribute_set_id, name, slug, value_type) VALUES ($1, 'is decaf', 'is-decaf', 'boolean')`, setID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO product_attribute_sets (product_id, attribute_set_id) VALUES ($1, $3), ($2, $3)`, rev.ID, other.ID, setID)
	require.NoError(t, err)

	runMigrationUp(t, tx, "109_white_coffee_attribute.sql")

	rows, err := tx.Query(ctx, `SELECT v.product_id FROM product_attribute_values v
		JOIN attribute_keys k ON k.id = v.attribute_key_id
		WHERE k.slug = 'is-white-coffee' AND k.value_type = 'boolean' AND k.attribute_set_id = $1 AND v.value = 'true'`, setID)
	require.NoError(t, err)
	defer rows.Close()
	var tagged []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		require.NoError(t, rows.Scan(&id))
		tagged = append(tagged, id)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []uuid.UUID{rev.ID}, tagged)
}
