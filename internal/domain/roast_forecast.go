package domain

import "github.com/google/uuid"

// SalesRunRateLine is one coffee's sales over a trailing window, split by
// channel and weighed. The roast forecast reads the last N days as the best
// guess for the next N: wholesale accounts reorder on a rhythm, and one-off
// retail moves at a steady clip, but neither is booked ahead the way a
// subscription renewal is.
//
// Subscription renewal orders are left out of RetailUnits/RetailGrams. The
// forecast counts renewals from the subscriptions themselves, by the date each
// one bills, and counting last week's renewals here as well would roast for
// them twice. Signup orders stay in: a new subscriber's first bag is not on any
// schedule, and last week's signups are the only guide to next week's.
//
// UnitsMissingWeight works as it does on RenewalForecastLine: bags counted in
// the units but weighing nothing, so the grams are an undercount.
type SalesRunRateLine struct {
	ProductID          uuid.UUID
	Title              string
	WholesaleUnits     int
	WholesaleGrams     int
	RetailUnits        int
	RetailGrams        int
	UnitsMissingWeight int
}

// RoastForecastLine is how much of one coffee to roast for the window ahead,
// built the way the roaster asked for it: wholesale, plus retail, plus a fixed
// share of retail for counter sales the site never sees.
//
//   - WholesaleGrams: wholesale sold over the trailing window (the run rate).
//   - RenewalGrams: active subscriptions due to bill inside the window.
//   - RetailGrams: one-off retail sold over the trailing window (the run rate).
//   - InStoreGrams: the in-store allowance, a share of RenewalGrams+RetailGrams.
//   - TotalGrams: the sum of the four, and what goes on the roast schedule.
type RoastForecastLine struct {
	ProductID          uuid.UUID
	Title              string
	Renewals           int // subscriptions renewing in the window
	WholesaleGrams     int
	RenewalGrams       int
	RetailGrams        int
	InStoreGrams       int
	TotalGrams         int
	UnitsMissingWeight int
}
