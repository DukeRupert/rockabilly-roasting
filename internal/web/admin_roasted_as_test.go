package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/testutil"
)

// committedBagOfArchivedCoffee commits a bag product whose one variant is
// linked to a coffee that has since been archived, the way a seasonal coffee
// goes, and returns the bag product, its variant, and the coffee.
func committedBagOfArchivedCoffee(t *testing.T) (bags, bag, coffee uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck

	c := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Holiday Blend"))
	b := testutil.CreateProduct(t, tx, testutil.WithProductTitle("Retail 12oz Bags"))
	v := testutil.CreateVariant(t, tx, b.ID)
	_, err = tx.Exec(ctx, `INSERT INTO variant_roasted_as (variant_id, product_id) VALUES ($1, $2)`, v.ID, c.ID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE products SET status = 'archived' WHERE id = $1`, c.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	t.Cleanup(func() {
		bg := context.Background()
		for _, q := range []struct {
			sql string
			arg any
		}{
			{`DELETE FROM audit_log WHERE resource_id = $1`, v.ID},
			{`DELETE FROM variants WHERE id = $1`, v.ID},
			{`DELETE FROM products WHERE id = ANY($1)`, []uuid.UUID{b.ID, c.ID}},
		} {
			_, err := testPool.Exec(bg, q.sql, q.arg)
			assert.NoError(t, err, q.sql)
		}
	})
	return b.ID, v.ID, c.ID
}

func roastedAsLink(t *testing.T, variantID uuid.UUID) *uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := testPool.QueryRow(context.Background(), `SELECT product_id FROM variant_roasted_as WHERE variant_id = $1`, variantID).Scan(&id)
	if err != nil {
		return nil
	}
	return &id
}

// A bag linked to a coffee that has since been archived: the Variants tab
// still shows that coffee selected, with its status and a warning, and
// pressing Save on the unchanged row keeps the link rather than clearing it.
func TestAdminRoastedAs_ArchivedLinkSurvivesSave(t *testing.T) {
	d := newTestDeps()
	bags, bag, coffee := committedBagOfArchivedCoffee(t)

	r := httptest.NewRequest(http.MethodGet, "/admin/catalog/"+bags.String()+"?tab=variants", nil)
	r.Header.Set("HX-Request", "true")
	r.SetPathValue("id", bags.String())
	w := httptest.NewRecorder()
	d.handleAdminProductEdit(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	page := w.Body.String()
	assert.Contains(t, page, fmt.Sprintf(`<option value="%s" selected>Holiday Blend (%s)</option>`, coffee, domain.ProductStatusArchived))
	assert.Contains(t, page, "That coffee isn't active.")

	// Save the row as the page renders it.
	form := url.Values{"roasted_as_product_id": {coffee.String()}}
	r = httptest.NewRequest(http.MethodPost, "/admin/catalog/"+bags.String()+"/variants/"+bag.String()+"/roasted-as", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetPathValue("id", bags.String())
	r.SetPathValue("variantID", bag.String())
	w = httptest.NewRecorder()
	d.handleAdminVariantRoastedAs(w, r)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())

	link := roastedAsLink(t, bag)
	require.NotNil(t, link, "the link survives an unchanged Save")
	assert.Equal(t, coffee, *link)
}
