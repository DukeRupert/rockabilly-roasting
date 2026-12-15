package storefront

import (
	"fmt"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/dukerupert/hiri/internal/domain"
)

// What the subscriptions page says after an action. The action's handler
// redirects to SubscriptionOutcomeURL, which carries a fixed key and the
// subscription it acted on; the page maps the key to fixed copy here and reads
// any date off that subscription as the customer's own list holds it. Nothing
// from the query string is ever rendered.

// SubscriptionOutcome is what an action did.
type SubscriptionOutcome string

const (
	OutcomeSkipped    SubscriptionOutcome = "skipped"
	OutcomeSkipUndone SubscriptionOutcome = "skip-undone"
	OutcomePaused     SubscriptionOutcome = "paused"
	OutcomeResumed    SubscriptionOutcome = "resumed"
	OutcomeCancelled  SubscriptionOutcome = "cancelled"
	OutcomeRetried    SubscriptionOutcome = "retried"
	OutcomeBoxSkipped SubscriptionOutcome = "box-skipped"
	OutcomeBoxPaused  SubscriptionOutcome = "box-paused"
	OutcomeAdded      SubscriptionOutcome = "added"
)

// SubscriptionOutcomeURL is where an action redirects: the subscriptions page,
// told what happened and to which subscription. A nil id names none.
func SubscriptionOutcomeURL(o SubscriptionOutcome, subID uuid.UUID) string {
	q := url.Values{"done": {string(o)}}
	if subID != uuid.Nil {
		q.Set("sub", subID.String())
	}
	return "/account/subscriptions?" + q.Encode()
}

// SubscriptionOutcomeMessage is the confirmation for a done key. sub is the
// subscription the action named, from the customer's own list, or nil; a
// message that quotes a date drops it when there is no subscription to read
// it from. ok is false for a key this page does not know.
func SubscriptionOutcomeMessage(done string, sub *domain.Subscription, tz *time.Location) (msg string, ok bool) {
	next := ""
	if sub != nil && sub.Status == domain.SubscriptionStatusActive {
		next = " Next shipment " + formatDateIn(sub.NextOrderAt, tz) + "."
	}
	switch SubscriptionOutcome(done) {
	case OutcomeSkipped, OutcomeBoxSkipped:
		return "Skipped." + next, true
	case OutcomeSkipUndone:
		return "Skip undone." + next, true
	case OutcomeResumed:
		return "Resumed." + next, true
	case OutcomePaused:
		return "Paused. Nothing ships until you resume.", true
	case OutcomeBoxPaused:
		return "Paused all. Nothing ships until you resume.", true
	case OutcomeCancelled:
		return "Cancelled.", true
	case OutcomeRetried:
		return "Trying your card again now. Check back in a minute.", true
	case OutcomeAdded:
		if next == "" {
			return "Added.", true
		}
		return "Added. It ships with the rest on " + formatDateIn(sub.NextOrderAt, tz) + ".", true
	}
	return "", false
}

// moveAllLabel opens the whole-shipment skip confirm: "Move both" reads
// better than "Move all 2". A box confirm only shows with two or more.
func moveAllLabel(n int) string {
	if n == 2 {
		return "Move both"
	}
	return fmt.Sprintf("Move all %d", n)
}
