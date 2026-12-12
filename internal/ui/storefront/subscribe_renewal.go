package storefront

import (
	"strings"
	"time"

	"github.com/dukerupert/hiri/internal/domain"
)

// CadencePhrase is a plan's schedule as the middle of a sentence: "every 2
// weeks", "every month". The pay step's "Then $X plus shipping every …" line
// uses it, so it reads the same as the plan names elsewhere on the page.
func CadencePhrase(interval domain.SubscriptionInterval, count int) string {
	return strings.ToLower(subscriptionIntervalLabel(interval, count))
}

// RenewalDate formats a renewal date the way the box summary does ("Jan 8,
// 2027"), in the merchant's zone.
func RenewalDate(t time.Time, loc *time.Location) string {
	return formatDateIn(t, loc)
}
