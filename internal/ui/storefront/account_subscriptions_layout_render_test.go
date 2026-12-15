package storefront

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// The subscriptions page answers the customer's question first: what is
// coming, when, where, and how to change it. These pin that shape: the card
// says what the coffee is and what a shipment costs, the box heading says
// where it ships, a one-item box does not offer a second pair of skip and
// pause, and the payment line, help and referral card come after the coffee.

func renderPage(t *testing.T, props AccountSubscriptionsProps) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, AccountSubscriptionsContent(props).Render(context.Background(), &buf))
	return buf.String()
}

func TestAccountSubscriptions_OneItemBoxHasNoBoxSkipOrPause(t *testing.T) {
	f := newBoxPageFixture(t)

	t.Run("one item: the card's own controls only", func(t *testing.T) {
		props := BuildAccountSubscriptionsProps(&domain.Customer{}, []AccountSubscriptionRow{
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
		}, f.tz)
		props.Choices = []SubscriptionChoice{{ProductTitle: "Decaf", BasePrice: 1900}}
		props.Plans = []domain.SubscriptionPlan{*f.weekly}
		html := renderPage(t, props)

		assert.NotContains(t, html, `action="/account/subscriptions/box/skip"`)
		assert.NotContains(t, html, `action="/account/subscriptions/box/pause"`)
		assert.NotContains(t, html, ">Skip this shipment</button>")
		assert.NotContains(t, html, ">Pause all</button>")
		assert.Contains(t, html, ">Add a coffee</button>", "adding is a box action, kept")
		assert.Contains(t, html, "Ships ", "the heading still names the day")
	})

	t.Run("two items: box skip and pause as before", func(t *testing.T) {
		html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Tea"),
		})
		assert.Contains(t, html, `action="/account/subscriptions/box/skip"`)
		assert.Contains(t, html, `action="/account/subscriptions/box/pause"`)
	})
}

func TestAccountSubscriptions_CardSaysWhatTheCustomerGets(t *testing.T) {
	f := newBoxPageFixture(t)
	monthly := &domain.SubscriptionPlan{ID: f.month.ID, Name: "Monthly", Interval: domain.SubscriptionIntervalEvery30Days, IntervalCount: 1, DiscountPct: 5}

	row := f.row(monthly, f.run, domain.SubscriptionStatusActive, "Switchblade")
	row.Subscription.Quantity = 2
	row.Variant = &domain.Variant{SKU: "RR-SWB-12WB"}
	row.VariantLabel = "Whole Bean · 12oz"
	base := 1800
	row.BasePrice = &base

	html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{row})
	assert.Contains(t, html, "Whole Bean · 12oz")
	assert.NotContains(t, html, "RR-SWB-12WB", "no SKU in the customer's view")
	assert.NotContains(t, html, "SKU")
	// $18.00 less 5% is $17.10, times two bags.
	assert.Regexp(t, `Monthly</span>\s*· 2 bags · <span[^>]*>\$34\.20</span> per shipment`, html)

	t.Run("no price on file: the plain count", func(t *testing.T) {
		row := f.row(monthly, f.run, domain.SubscriptionStatusActive, "Switchblade")
		row.Subscription.Quantity = 2
		html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{row})
		assert.Contains(t, html, "· Qty 2")
		assert.NotContains(t, html, "per shipment")
	})
}

// The box heading names the day, so its cards do not repeat it. A card with
// no box (as the date-zone tests render it) still does.
func TestAccountSubscriptions_BoxedCardLeavesTheDateToTheHeading(t *testing.T) {
	f := newBoxPageFixture(t)
	html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{
		f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
	})
	assert.NotContains(t, html, "Next order ships")
	assert.Contains(t, html, ">Ships "+formatDateIn(f.run, f.tz)+"</h2>", "the heading names it")
}

func TestAccountSubscriptions_ShowsWhereItShips(t *testing.T) {
	f := newBoxPageFixture(t)
	addr := &domain.Address{ID: f.home, FirstName: "Sam", LastName: "Rider", Line1: "123 Main St", City: "Spokane", State: "WA", PostalCode: "99201"}

	active := f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee")
	active.ShipTo = addr
	paused := f.row(f.weekly, f.run, domain.SubscriptionStatusPaused, "Tea")
	paused.ShipTo = addr

	html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{active, paused})
	assert.Equal(t, 2, strings.Count(html, "123 Main St, Spokane"), "the box heading and the paused card")
	assert.Equal(t, 2, strings.Count(html, `href="/account/addresses" class="text-rust underline underline-offset-2 hover:text-rust-deep">Change address</a>`))
	assert.NotContains(t, html, "99201", "never the ZIP")
	assert.NotContains(t, html, "Rider", "never the name")

	t.Run("no address of theirs: no line", func(t *testing.T) {
		html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
		})
		assert.NotContains(t, html, "Change address")
	})
}

// The coffee comes first. The payment line, the help and the referral offer
// follow it, in that order.
func TestAccountSubscriptions_SubscriptionsComeFirst(t *testing.T) {
	f := newBoxPageFixture(t)
	stripeID := "cus_test"
	props := BuildAccountSubscriptionsProps(&domain.Customer{StripeCustomerID: &stripeID}, []AccountSubscriptionRow{
		f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
	}, f.tz)
	props.Referral = &AccountReferral{Code: "SAM-7K2Q", Offer: "50% off"}
	html := renderPage(t, props)

	card := strings.Index(html, "Coffee</h3>")
	payment := strings.Index(html, `action="/account/billing-portal"`)
	help := strings.Index(html, "data-subscription-help")
	referral := strings.Index(html, "SAM-7K2Q")
	require.Positive(t, card)
	assert.Less(t, card, payment, "the payment line follows the subscriptions")
	assert.Less(t, payment, help, "then the help")
	assert.Less(t, help, referral, "and the referral card last")

	t.Run("referral still shows with no subscriptions", func(t *testing.T) {
		props := BuildAccountSubscriptionsProps(&domain.Customer{}, nil, f.tz)
		props.Referral = &AccountReferral{Code: "SAM-7K2Q", Offer: "50% off"}
		html := renderPage(t, props)
		assert.Less(t, strings.Index(html, "No subscriptions"), strings.Index(html, "SAM-7K2Q"))
	})
}

// Cancel is a quiet link on every state, last among the actions, and every
// confirm backs out with the same words.
func TestAccountSubscriptions_CardActions(t *testing.T) {
	f := newBoxPageFixture(t)
	html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{
		f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
		f.row(f.weekly, f.run, domain.SubscriptionStatusPaused, "Tea"),
		f.row(f.weekly, f.run.AddDate(0, 0, 1), domain.SubscriptionStatusPastDue, "Chai"),
	})

	assert.NotContains(t, html, "Nope")
	assert.NotContains(t, html, "border-rust bg-paper text-rust", "no rust-outlined Cancel button")
	assert.Equal(t, 3, strings.Count(html, `class="`+subCancelLink+`"`), "one quiet Cancel per card")

	// Active card order: Skip, Change, Pause, Cancel. Change shows only with
	// something to change to, so look at the three that always render.
	active := html[strings.Index(html, "Coffee</h3>"):strings.Index(html, "Tea</h3>")]
	skip := strings.Index(active, "Skip next shipment")
	pause := strings.Index(active, ">Pause</button>")
	cancel := strings.Index(active, ">Cancel</button>")
	require.Positive(t, skip)
	assert.Less(t, skip, pause)
	assert.Less(t, pause, cancel)
}
