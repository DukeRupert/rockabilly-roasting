package storefront

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// Skipping the next shipment is one tap and a confirm that says what will
// happen: the date skipped, the date it ships instead, and, in a box with
// others, that they go without it.

func TestSubscriptionCard_SkipIsOneTapWithADatedConfirm(t *testing.T) {
	f := newBoxPageFixture(t)
	row := f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee")
	row.SkipNextTo = f.run.AddDate(0, 0, 7)
	html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{row})

	assert.Contains(t, html, ">Skip next shipment</button>")
	confirm := cut(t, html, "data-skip-confirm")
	assert.Contains(t, confirm, "Skip <strong class=\"text-ink font-special\">"+formatDateIn(f.run, f.tz)+"</strong>?")
	assert.Contains(t, confirm, "Your next one ships <strong class=\"text-ink font-special\">"+formatDateIn(row.SkipNextTo, f.tz)+"</strong>.")
	assert.Contains(t, confirm, "Nothing is charged for the one you skip.")
	// The first step is the skip-one form, with no field to fill in.
	assert.Contains(t, confirm, `<input type="hidden" name="intervals" value="1">`)
	assert.NotContains(t, html, `id="skip-count-`, "the skip-the-next-N select is gone")
	assert.Contains(t, confirm, ">Yes, skip</button>")
	assert.Contains(t, confirm, ">Never mind</button>")
	// A different date is one link in, with the existing date form.
	assert.Contains(t, confirm, ">Pick a different date</button>")
	assert.Contains(t, confirm, `name="skip_mode" value="date"`)

	t.Run("no preview, no promised date", func(t *testing.T) {
		row := f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee")
		html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{row})
		confirm := cut(t, html, "data-skip-confirm")
		assert.NotContains(t, confirm, "Your next one ships")
		assert.Contains(t, confirm, "Nothing is charged for the one you skip.")
	})
}

func TestSubscriptionCard_SkipWarnsBeforeSplittingABox(t *testing.T) {
	f := newBoxPageFixture(t)

	t.Run("two in the box: warned", func(t *testing.T) {
		html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Tea"),
		})
		assert.Equal(t, 2, strings.Count(html, "data-split-warning"), "on each card's confirm")
		assert.Contains(t, html, "The rest of this shipment still goes out on "+formatDateIn(f.run, f.tz)+" without it.")
		assert.Equal(t, 2, strings.Count(html, "use Skip this shipment above"), "the box offers it, so point to it")
		assert.Contains(t, html, ">Skip this shipment</button>")
	})

	// The pointer only when the box button is there to press.
	for name, rows := range map[string][]AccountSubscriptionRow{
		"a past-due box-mate": {
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
			f.row(f.weekly, f.run, domain.SubscriptionStatusPastDue, "Tea"),
		},
		"past the skip window": {
			f.row(f.weekly, f.run.AddDate(0, 0, 75), domain.SubscriptionStatusActive, "Coffee"),
			f.row(f.weekly, f.run.AddDate(0, 0, 75), domain.SubscriptionStatusActive, "Tea"),
		},
	} {
		t.Run(name+": warned, no pointer", func(t *testing.T) {
			html := renderAccountSubscriptions(t, f, rows)
			require.Contains(t, html, "data-split-warning")
			assert.NotContains(t, html, ">Skip this shipment</button>")
			assert.NotContains(t, html, "use Skip this shipment above")
		})
	}

	t.Run("alone in the box: nothing to split", func(t *testing.T) {
		html := renderAccountSubscriptions(t, f, []AccountSubscriptionRow{
			f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
		})
		assert.NotContains(t, html, "data-split-warning")
	})
}

func TestSubscriptionBox_SkipConfirmsWithTheDefaultDay(t *testing.T) {
	f := newBoxPageFixture(t)
	props := BuildAccountSubscriptionsProps(&domain.Customer{}, []AccountSubscriptionRow{
		f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
		f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Tea"),
		f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Cocoa"),
	}, f.tz)
	require.Len(t, props.Boxes, 1)
	box := props.Boxes[0]
	require.NotEmpty(t, box.SkipDefault)

	html := renderPage(t, props)
	confirm := cut(t, html, "data-box-skip-confirm")
	assert.Contains(t, confirm, "Move all 3 to <strong class=\"text-ink font-special\">"+dayLabel(box.SkipDefault, f.tz)+"</strong>?")
	assert.Contains(t, confirm, `<input type="hidden" name="resume_on" value="`+box.SkipDefault+`">`)
	assert.Contains(t, confirm, ">Pick a different date</button>")
	assert.Contains(t, confirm, `type="date"`)
}

func TestSubscriptionOutcomeMessage(t *testing.T) {
	f := newBoxPageFixture(t)
	active := &domain.Subscription{ID: uuid.New(), Status: domain.SubscriptionStatusActive, NextOrderAt: f.run}
	paused := &domain.Subscription{ID: uuid.New(), Status: domain.SubscriptionStatusPaused, NextOrderAt: f.run}
	date := formatDateIn(f.run, f.tz)

	for _, tc := range []struct {
		done string
		sub  *domain.Subscription
		want string
	}{
		{"skipped", active, "Skipped. Next shipment " + date + "."},
		{"skipped", nil, "Skipped."},
		{"box-skipped", active, "Skipped. Next shipment " + date + "."},
		{"skip-undone", active, "Skip undone. Next shipment " + date + "."},
		{"resumed", active, "Resumed. Next shipment " + date + "."},
		{"paused", paused, "Paused. Nothing ships until you resume."},
		{"box-paused", nil, "Paused all. Nothing ships until you resume."},
		{"cancelled", nil, "Cancelled."},
		{"retried", nil, "Trying your card again now. Check back in a minute."},
		{"added", active, "Added. It ships with the rest on " + date + "."},
		{"added", nil, "Added."},
	} {
		got, ok := SubscriptionOutcomeMessage(tc.done, tc.sub, f.tz)
		assert.True(t, ok, tc.done)
		assert.Equal(t, tc.want, got, tc.done)
	}

	for _, unknown := range []string{"", "nope", "<script>", "Skipped"} {
		_, ok := SubscriptionOutcomeMessage(unknown, active, f.tz)
		assert.False(t, ok, "%q is not a key", unknown)
	}
}

func TestSubscriptionOutcomeURL(t *testing.T) {
	id := uuid.New()
	assert.Equal(t, "/account/subscriptions?done=paused&sub="+id.String(), SubscriptionOutcomeURL(OutcomePaused, id))
	assert.Equal(t, "/account/subscriptions?done=box-paused", SubscriptionOutcomeURL(OutcomeBoxPaused, uuid.Nil))
}

// A full page load says it inline, announced.
func TestAccountSubscriptions_NoticeRendersAsStatus(t *testing.T) {
	f := newBoxPageFixture(t)
	props := BuildAccountSubscriptionsProps(&domain.Customer{}, []AccountSubscriptionRow{
		f.row(f.weekly, f.run, domain.SubscriptionStatusActive, "Coffee"),
	}, f.tz)
	props.Notice = "Cancelled."
	html := renderPage(t, props)
	assert.Regexp(t, `<p role="status"[^>]*data-subscription-notice>Cancelled\.</p>`, html)

	props.Notice = ""
	assert.NotContains(t, renderPage(t, props), "data-subscription-notice")
}

func TestMoveAllLabel(t *testing.T) {
	assert.Equal(t, "Move both", moveAllLabel(2))
	assert.Equal(t, "Move all 3", moveAllLabel(3))
}

func TestBagsLabel(t *testing.T) {
	assert.Equal(t, "1 bag", bagsLabel(1))
	assert.Equal(t, "2 bags", bagsLabel(2))
}

// cut returns the element that carries marker, up to the next card, so an
// assertion on a confirm is not satisfied elsewhere on the page.
func cut(t *testing.T, html, marker string) string {
	t.Helper()
	start := strings.Index(html, marker)
	require.GreaterOrEqual(t, start, 0, "%s renders", marker)
	end := len(html)
	if next := strings.Index(html[start:], "shadow-stamp p-5"); next > 0 {
		end = start + next
	}
	return html[start:end]
}
