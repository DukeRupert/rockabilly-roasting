package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/testutil"
)

// withShippingConfig commits a changed shipping config for one test and puts
// the original back afterwards. The handler opens its own transaction, so the
// change has to be committed to be seen.
func withShippingConfig(t *testing.T, d *Deps, change func(*domain.ShippingConfig)) {
	t.Helper()
	ctx := context.Background()
	set := func(cfg domain.ShippingConfig) {
		tx, err := testPool.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, d.CheckoutService.UpdateShippingConfig(ctx, tx, cfg, testutil.TestActor()))
		require.NoError(t, tx.Commit(ctx))
	}

	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	before, err := d.CheckoutService.GetShippingConfig(ctx, tx)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))

	restore := *before
	t.Cleanup(func() { set(restore) })

	cfg := *before
	change(&cfg)
	set(cfg)
}

// The shipping page once hardcoded "$40" while checkout waived shipping at
// $50. These drive the real handler against the settings table, so the page
// can only say what checkout charges.
func TestShippingPageQuotesShippingSettings(t *testing.T) {
	d := newSubscribeDeps(t)
	threshold := 4250
	withShippingConfig(t, d, func(c *domain.ShippingConfig) {
		c.FlatRateCents = 725
		c.FreeShippingThreshold = &threshold
		c.LocalZipCodes = []string{"99336"}
		c.LocalDeliveryEnabled = true
		c.LocalPickupEnabled = false
	})

	want := "Shipping is a flat $7.25 per order. Orders of $42.50 or more ship free, counted after any discount. " +
		"Local delivery is free, and checkout offers it when your address is in our delivery area."

	for name, hx := range map[string]bool{"full page": false, "htmx fragment": true} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/shipping", nil)
			if hx {
				req.Header.Set("HX-Request", "true")
			}
			rec := httptest.NewRecorder()
			d.handleShippingPage(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), want)
			assert.NotContains(t, rec.Body.String(), "$40")
			assert.Contains(t, rec.Body.String(), "included. In Kennewick, Pasco and Richland, our van also delivers",
				"delivery is on, so the van is named, a sentence of its own")
		})
	}
}

// A local channel is only offered to a local zip, so with no local zips the
// page must not promise free local delivery even if the toggle is on.
func TestShippingPageNoLocalZipsNoLocalPromise(t *testing.T) {
	d := newSubscribeDeps(t)
	withShippingConfig(t, d, func(c *domain.ShippingConfig) {
		c.LocalZipCodes = nil
		c.LocalDeliveryEnabled = true
		c.LocalPickupEnabled = true
	})

	rec := httptest.NewRecorder()
	d.handleShippingPage(rec, httptest.NewRequest(http.MethodGet, "/shipping", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "Local delivery")
	assert.NotContains(t, rec.Body.String(), "Pickup at the shop")
	assert.NotContains(t, rec.Body.String(), "our van", "no van promise when checkout won't offer delivery")
}
