package app_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
)

// Kagen's rule: wholesale, plus retail, plus 20% of retail for counter sales.
// The allowance is on retail only (renewals and one-off alike), never on
// wholesale, and a coffee that turns up in only one source still gets a line.
func TestBuildRoastForecast_WholesalePlusRetailPlusInStore(t *testing.T) {
	chopTop, hotRod, ironHorse := uuid.New(), uuid.New(), uuid.New()

	renewals := []domain.RenewalForecastLine{
		{ProductID: chopTop, Title: "Chop Top", Subscriptions: 3, WeightGrams: 1000},
		{ProductID: hotRod, Title: "Hot Rod", Subscriptions: 1, WeightGrams: 500},
	}
	runRate := []domain.SalesRunRateLine{
		{ProductID: chopTop, Title: "Chop Top", WholesaleGrams: 5000, RetailGrams: 1500},
		// Wholesale only: no retail, so no in-store allowance.
		{ProductID: ironHorse, Title: "Iron Horse", WholesaleGrams: 2000},
	}

	lines := app.BuildRoastForecast(renewals, runRate)
	require.Len(t, lines, 3, "one line per coffee, whichever sources it came from")

	byTitle := map[string]domain.RoastForecastLine{}
	for _, l := range lines {
		byTitle[l.Title] = l
	}

	ct := byTitle["Chop Top"]
	assert.Equal(t, 3, ct.Renewals)
	assert.Equal(t, 5000, ct.WholesaleGrams)
	assert.Equal(t, 1000, ct.RenewalGrams)
	assert.Equal(t, 1500, ct.RetailGrams)
	assert.Equal(t, 500, ct.InStoreGrams, "20% of 2500g retail; wholesale is not padded")
	assert.Equal(t, 5000+2500+500, ct.TotalGrams)

	assert.Equal(t, 100, byTitle["Hot Rod"].InStoreGrams, "renewal-only coffee still gets the allowance")
	assert.Equal(t, 600, byTitle["Hot Rod"].TotalGrams)

	assert.Zero(t, byTitle["Iron Horse"].InStoreGrams, "wholesale-only coffee gets none")
	assert.Equal(t, 2000, byTitle["Iron Horse"].TotalGrams)

	assert.Equal(t, []string{"Chop Top", "Iron Horse", "Hot Rod"},
		[]string{lines[0].Title, lines[1].Title, lines[2].Title}, "heaviest first")
}

// Missing weights from either source add up on the coffee's line, and a coffee
// whose only bags are weightless still shows, so the card can say it is short.
func TestBuildRoastForecast_CarriesMissingWeights(t *testing.T) {
	id := uuid.New()
	lines := app.BuildRoastForecast(
		[]domain.RenewalForecastLine{{ProductID: id, Title: "Mystery", Subscriptions: 1, UnitsMissingWeight: 2}},
		[]domain.SalesRunRateLine{{ProductID: id, Title: "Mystery", RetailUnits: 3, UnitsMissingWeight: 3}},
	)
	require.Len(t, lines, 1)
	assert.Equal(t, 5, lines[0].UnitsMissingWeight)
	assert.Zero(t, lines[0].TotalGrams)
}

func TestBuildRoastForecast_Empty(t *testing.T) {
	assert.Empty(t, app.BuildRoastForecast(nil, nil))
}

// The allowance rounds to the nearest gram: 20% of 3g is 0.6g, which is 1g,
// not 0.
func TestBuildRoastForecast_InStoreRounds(t *testing.T) {
	lines := app.BuildRoastForecast(nil, []domain.SalesRunRateLine{{ProductID: uuid.New(), Title: "Tiny", RetailGrams: 3}})
	require.Len(t, lines, 1)
	assert.Equal(t, 1, lines[0].InStoreGrams)
}
