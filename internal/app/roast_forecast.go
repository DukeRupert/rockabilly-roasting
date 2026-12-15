package app

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
)

// InStoreBufferPct is the share of retail added for counter sales: bags sold
// over the counter at the shop never pass through this system, so the online
// numbers alone under-roast. Kagen's rule of thumb is 20%, applied to retail
// only (counter sales are retail; they say nothing about wholesale demand).
// Fixed here rather than a setting until someone needs to change it.
const InStoreBufferPct = 20

// SalesRunRate returns each coffee's wholesale and one-off retail sales over the
// `days` days before now, the half-open window [now-days, now). The roast
// forecast reads it as the run rate for the same number of days ahead.
func (s *OrderService) SalesRunRate(ctx context.Context, tx pgx.Tx, now time.Time, days int) ([]domain.SalesRunRateLine, error) {
	if days <= 0 {
		return nil, nil
	}
	if days > RenewalForecastMaxDays {
		days = RenewalForecastMaxDays
	}
	lines, err := s.orders.SalesRunRate(ctx, tx, now.AddDate(0, 0, -days), now)
	if err != nil {
		return nil, fmt.Errorf("sales run rate: %w", err)
	}
	return lines, nil
}

// BuildRoastForecast merges the renewals due in the window ahead with the
// trailing run rate, one line per coffee, and adds the in-store allowance:
//
//	total = wholesale + renewals + one-off retail + InStoreBufferPct% of (renewals + one-off retail)
//
// The allowance is worked out per coffee, so the lines add up to the headline
// and each coffee carries the in-store share of its own retail. Lines come back
// heaviest first, title as the tiebreak.
func BuildRoastForecast(renewals []domain.RenewalForecastLine, runRate []domain.SalesRunRateLine) []domain.RoastForecastLine {
	byProduct := make(map[uuid.UUID]*domain.RoastForecastLine, len(renewals)+len(runRate))
	line := func(id uuid.UUID, title string) *domain.RoastForecastLine {
		l, ok := byProduct[id]
		if !ok {
			l = &domain.RoastForecastLine{ProductID: id, Title: title}
			byProduct[id] = l
		}
		return l
	}
	for _, r := range renewals {
		l := line(r.ProductID, r.Title)
		l.Renewals += r.Subscriptions
		l.RenewalGrams += r.WeightGrams
		l.UnitsMissingWeight += r.UnitsMissingWeight
	}
	for _, r := range runRate {
		l := line(r.ProductID, r.Title)
		l.WholesaleGrams += r.WholesaleGrams
		l.RetailGrams += r.RetailGrams
		l.UnitsMissingWeight += r.UnitsMissingWeight
	}

	out := make([]domain.RoastForecastLine, 0, len(byProduct))
	for _, l := range byProduct {
		retail := l.RenewalGrams + l.RetailGrams
		// Round to the nearest gram rather than truncating, so a run of small
		// coffees doesn't each lose a fraction of a gram from the allowance.
		l.InStoreGrams = (retail*InStoreBufferPct + 50) / 100
		l.TotalGrams = l.WholesaleGrams + retail + l.InStoreGrams
		// A coffee whose only sales were weightless bags still belongs on the
		// list: it carries the missing-weight warning even at 0 lb.
		if l.TotalGrams == 0 && l.UnitsMissingWeight == 0 {
			continue
		}
		out = append(out, *l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalGrams != out[j].TotalGrams {
			return out[i].TotalGrams > out[j].TotalGrams
		}
		return out[i].Title < out[j].Title
	})
	return out
}
