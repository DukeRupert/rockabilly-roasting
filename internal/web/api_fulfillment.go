package web

import (
	"context"
	"math"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
)

// handleAPIFulfillmentQueue is GET /api/v1/fulfillment: one view of the
// fulfillment queue, filtered exactly as the admin's Fulfillment tabs are
// (applyFulfillmentViewFilter), with every view's count. Both channels unless
// one is asked for.
func (d *Deps) handleAPIFulfillmentQueue(w http.ResponseWriter, r *http.Request) {
	limit, offset := apiPage(r)
	view := queryString(r, "view")
	if view == "" {
		view = "needs_action"
	}
	channel := apiChannel(r)
	f := store.OrderFilter{Channel: channel, Limit: limit, Offset: offset}
	applyFulfillmentViewFilter(view, &f)

	ctx := r.Context()
	out := api.FulfillmentQueue{View: view}
	out.Limit, out.Offset = limit, offset
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		orders, txErr := d.OrderService.ListOrders(ctx, tx, f)
		if txErr != nil {
			return txErr
		}
		if out.Total, txErr = d.OrderService.CountOrders(ctx, tx, f); txErr != nil {
			return txErr
		}
		counts, txErr := d.OrderService.CountFulfillmentViews(ctx, tx, channel)
		if txErr != nil {
			return txErr
		}
		out.Counts = api.FulfillmentCounts{
			NeedsAction: counts.NeedsAction, ReadyToShip: counts.ReadyToShip, Shipped: counts.Shipped,
			Delivered: counts.Delivered, All: counts.All, LoadList: counts.LoadList,
		}
		out.Items, txErr = d.apiQueueOrders(ctx, tx, orders)
		return txErr
	}); err != nil {
		Error(w, r, err)
		return
	}
	JSON(w, http.StatusOK, out)
}

// handleAPILoadList is GET /api/v1/fulfillment/load-list: every local
// delivery order waiting to go out and the coffee to load for them, from the
// same loader as the admin's Load list page, with nothing unchecked.
func (d *Deps) handleAPILoadList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := api.LoadList{Orders: []api.QueueOrder{}, Lines: []api.LoadLine{}}
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		roster, lines, txErr := d.loadDeliveryLoadList(ctx, tx, apiChannel(r), nil, false)
		if txErr != nil {
			return txErr
		}
		for _, row := range roster {
			out.Orders = append(out.Orders, api.QueueOrder{
				OrderSummary:   apiOrderSummary(&row.Order, row.CustomerName),
				AccountPastDue: row.AccountPastDue,
			})
		}
		for _, l := range lines {
			out.Lines = append(out.Lines, api.LoadLine{
				ProductID: l.ProductID.String(), Title: l.Title, Units: l.Units,
				WeightGrams: l.WeightGrams, Pounds: gramsToPounds(l.WeightGrams),
				UnitsMissingWeight: l.UnitsMissingWeight,
			})
		}
		return nil
	}); err != nil {
		Error(w, r, err)
		return
	}
	JSON(w, http.StatusOK, out)
}

// apiQueueOrders is orders as the queue answers them: each with its
// customer's name, and a wholesale account past terms flagged, as the
// admin's queue flags it.
func (d *Deps) apiQueueOrders(ctx context.Context, tx pgx.Tx, orders []domain.Order) ([]api.QueueOrder, error) {
	var wholesale []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, o := range orders {
		if o.Channel == domain.OrderChannelWholesale && o.CustomerID != nil && !seen[*o.CustomerID] {
			seen[*o.CustomerID] = true
			wholesale = append(wholesale, *o.CustomerID)
		}
	}
	pastDue := map[uuid.UUID]bool{}
	if len(wholesale) > 0 {
		var err error
		if pastDue, err = d.OrderService.PastDueCustomerFlags(ctx, tx, wholesale); err != nil {
			return nil, err
		}
	}
	names := customerNames{d: d}
	out := make([]api.QueueOrder, 0, len(orders))
	for i := range orders {
		name, err := names.of(ctx, tx, orders[i].CustomerID)
		if err != nil {
			return nil, err
		}
		q := api.QueueOrder{OrderSummary: apiOrderSummary(&orders[i], name)}
		if cid := orders[i].CustomerID; cid != nil && orders[i].Channel == domain.OrderChannelWholesale {
			q.AccountPastDue = pastDue[*cid]
		}
		out = append(out, q)
	}
	return out, nil
}

// apiChannel is the request's channel parameter, nil for both.
func apiChannel(r *http.Request) *domain.OrderChannel {
	v := queryString(r, "channel")
	if v == "" {
		return nil
	}
	c := domain.OrderChannel(v)
	return &c
}

// gramsToPounds is g in pounds, to the hundredth.
func gramsToPounds(g int) float64 {
	return math.Round(float64(g)/453.59237*100) / 100
}
