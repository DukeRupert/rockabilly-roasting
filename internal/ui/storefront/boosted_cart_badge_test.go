package storefront

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/ui/layouts"
)

// The two pages that load the cart refresh the header badge on a boosted
// navigation.
func TestCartPagesSyncTheBadgeOnBoostedNavigation(t *testing.T) {
	ctx := layouts.WithBoostedPage(context.Background())
	for name, page := range map[string]func() error{
		"cart": func() error {
			var buf bytes.Buffer
			err := CartPage(CartPageProps{CartCount: 3}).Render(ctx, &buf)
			assert.Contains(t, buf.String(), `<span id="cart-badge" hx-swap-oob="true">· 3</span>`)
			return err
		},
		"wholesale checkout": func() error {
			var buf bytes.Buffer
			err := WholesaleCheckoutPage(WholesaleCheckoutProps{CartCount: 4}).Render(ctx, &buf)
			assert.Contains(t, buf.String(), `<span id="cart-badge" hx-swap-oob="true">· 4</span>`)
			return err
		},
	} {
		require.NoError(t, page(), name)
	}
}
