package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// Archiving from the product page: a seasonal coffee with subscribers and no
// follow-on is refused with a message staff can act on, and one with a
// follow-on queues the move in the same transaction as the archive.

// committedSeasonalWithSubscriber commits an active seasonal coffee with one
// subscriber, and returns its id and a second active coffee's.
func committedSeasonalWithSubscriber(t *testing.T) (seasonal, other uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck

	p := testutil.CreateProduct(t, tx, testutil.WithProductStatus(domain.ProductStatusActive))
	o := testutil.CreateProduct(t, tx, testutil.WithProductStatus(domain.ProductStatusActive))
	v := testutil.CreateVariant(t, tx, p.ID)
	ov := testutil.CreateVariant(t, tx, o.ID)
	_, err = tx.Exec(ctx, `UPDATE products SET subscribable = true WHERE id = ANY($1)`, []uuid.UUID{p.ID, o.ID})
	require.NoError(t, err)

	var setID, keyID uuid.UUID
	slug := "profile-" + uuid.NewString()[:8]
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO attribute_sets (name, slug) VALUES ($1, $1) RETURNING id`, slug).Scan(&setID))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO attribute_keys (attribute_set_id, name, slug, value_type) VALUES ($1, 'is seasonal', 'is-seasonal', 'boolean') RETURNING id`, setID).Scan(&keyID))
	_, err = tx.Exec(ctx, `INSERT INTO product_attribute_values (product_id, attribute_key_id, value) VALUES ($1, $2, 'true')`, p.ID, keyID)
	require.NoError(t, err)

	subs := store.NewSubscriptionStore(nil)
	customer := testutil.CreateCustomer(t, tx)
	addr := testutil.CreateAddress(t, tx, customer.ID)
	plan, err := subs.CreatePlan(ctx, tx, store.CreatePlanParams{
		Name: "Monthly " + slug, Interval: domain.SubscriptionIntervalEvery30Days, IntervalCount: 1, IsActive: true,
	})
	require.NoError(t, err)
	next := time.Now().AddDate(0, 0, 10)
	sub, err := subs.Create(ctx, tx, store.CreateSubscriptionParams{
		CustomerID: customer.ID, PlanID: plan.ID, VariantID: v.ID, Quantity: 1,
		Status: domain.SubscriptionStatusActive, ShippingAddressID: addr.ID,
		CurrentPeriodStart: next.AddDate(0, 0, -30), CurrentPeriodEnd: next, NextOrderAt: next,
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	t.Cleanup(func() {
		bg := context.Background()
		for _, q := range []struct {
			sql string
			arg any
		}{
			{`DELETE FROM subscriptions WHERE id = $1`, sub.ID},
			{`DELETE FROM subscription_plans WHERE id = $1`, plan.ID},
			{`DELETE FROM attribute_sets WHERE id = $1`, setID},
			{`DELETE FROM variants WHERE id = ANY($1)`, []uuid.UUID{v.ID, ov.ID}},
			{`DELETE FROM products WHERE id = ANY($1)`, []uuid.UUID{p.ID, o.ID}},
			{`DELETE FROM river_job WHERE kind = 'seasonal_follow_on' AND args->>'product_id' = $1`, p.ID.String()},
		} {
			_, err := testPool.Exec(bg, q.sql, q.arg)
			assert.NoError(t, err, q.sql)
		}
	})
	return p.ID, o.ID
}

func postArchive(t *testing.T, d *Deps, id uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"status": {string(domain.ProductStatusArchived)}}
	r := httptest.NewRequest(http.MethodPost, "/admin/catalog/"+id.String()+"/status", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("HX-Request", "true")
	r.SetPathValue("id", id.String())
	w := httptest.NewRecorder()
	d.handleAdminProductStatusUpdate(w, r)
	return w
}

func productStatusOf(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var s string
	require.NoError(t, testPool.QueryRow(context.Background(), `SELECT status FROM products WHERE id = $1`, id).Scan(&s))
	return s
}

func followOnJobs(t *testing.T, id uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM river_job WHERE kind = 'seasonal_follow_on' AND args->>'product_id' = $1`, id.String()).Scan(&n))
	return n
}

func TestAdminArchiveSeasonal(t *testing.T) {
	t.Run("refused without a follow-on, with the reason in the toast", func(t *testing.T) {
		d := newTestDeps()
		withRiver(t, d)
		seasonal, _ := committedSeasonalWithSubscriber(t)

		w := postArchive(t, d, seasonal)
		assert.Contains(t, w.Body.String(), "choose a follow-on coffee")
		assert.Equal(t, "none", w.Header().Get("HX-Reswap"), "the Archive button swaps the whole page; a refusal must leave it")
		assert.NotContains(t, w.Body.String(), `id="status-panel"`)
		assert.Equal(t, string(domain.ProductStatusActive), productStatusOf(t, seasonal))
		assert.Zero(t, followOnJobs(t, seasonal))
	})

	t.Run("with a follow-on, archives and queues the move", func(t *testing.T) {
		d := newTestDeps()
		withRiver(t, d)
		seasonal, other := committedSeasonalWithSubscriber(t)
		_, err := testPool.Exec(context.Background(), `UPDATE products SET follow_on_product_id = $2 WHERE id = $1`, seasonal, other)
		require.NoError(t, err)

		w := postArchive(t, d, seasonal)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, string(domain.ProductStatusArchived), productStatusOf(t, seasonal))
		assert.Equal(t, 1, followOnJobs(t, seasonal))
	})
}
