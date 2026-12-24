package admin

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/a-h/templ"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// Every place a retail order is listed marks subscription orders, in words as
// well as color, and leaves one-time orders unmarked. Tables and phone cards are both
// rendered on every page, so each expected marker appears twice.
func TestOrderRows_ShowRetailOrderType(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	row := func(channel domain.OrderChannel, account domain.AccountType, sub bool) OrderRow {
		return OrderRow{
			Order: domain.Order{
				ID: uuid.New(), Number: "RR-1", Channel: channel, PlacedAt: now,
				Status: domain.OrderStatusConfirmed, ShippingMethod: domain.ShippingMethodShipped,
			},
			CustomerName: "Pat", AccountType: account, Subscription: sub,
		}
	}
	const subBadge, tint = ">Subscription</span>", "row-link-subscription"

	pages := map[string]func(OrderRow) templ.Component{
		"orders list": func(r OrderRow) templ.Component {
			return OrderListContent(OrderListProps{BasePath: "/admin/orders", Rows: []OrderRow{r}, MerchantTZ: time.UTC, Now: now})
		},
		"fulfillment action view": func(r OrderRow) templ.Component {
			return FulfillmentListContent(FulfillmentListProps{BasePath: "/admin/fulfillment", View: "needs_action",
				Groups: GroupRowsByShippingMethod([]OrderRow{r}), MerchantTZ: time.UTC, Now: now})
		},
		"fulfillment flat view": func(r OrderRow) templ.Component {
			return FulfillmentListContent(FulfillmentListProps{BasePath: "/admin/fulfillment", View: "shipped",
				Rows: []OrderRow{r}, MerchantTZ: time.UTC, Now: now})
		},
	}
	cases := []struct {
		name      string
		row       OrderRow
		subs, hue int
	}{
		{"subscription", row(domain.OrderChannelRetail, domain.AccountTypeRetail, true), 2, 2},
		{"one-time", row(domain.OrderChannelRetail, domain.AccountTypeRetail, false), 0, 0},
		{"wholesale", row(domain.OrderChannelWholesale, domain.AccountTypeWholesale, false), 0, 0},
	}
	for page, render := range pages {
		for _, tc := range cases {
			t.Run(page+"/"+tc.name, func(t *testing.T) {
				var buf bytes.Buffer
				require.NoError(t, render(tc.row).Render(context.Background(), &buf))
				html := buf.Bytes()
				assert.Equal(t, tc.subs, bytes.Count(html, []byte(subBadge)), "subscription badges")
				assert.NotContains(t, string(html), "One-time")
				assert.Equal(t, tc.hue, bytes.Count(html, []byte(tint)), "tinted rows")
			})
		}
	}
}
