package web

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
)

// The order write routes. Each calls the service the admin's button calls,
// in the API's write transaction (apiWrite), and answers with the order as
// orders.get shows it. The services queue their customer emails in that
// transaction, so a dry run sends none.

// orderStep is an OrderService method that moves an order one step.
type orderStep func(ctx context.Context, tx pgx.Tx, id uuid.UUID, actor app.Actor) (*domain.Order, error)

// apiOrderStep answers a write that runs one order step and takes no body.
func (d *Deps) apiOrderStep(step orderStep) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := apiPathID(r)
		if err != nil {
			Error(w, r, err)
			return
		}
		d.apiWrite(w, r, nil, func(ctx context.Context, tx pgx.Tx) (api.Result, error) {
			if _, err := step(ctx, tx, id, staffActor(r)); err != nil {
				return nil, err
			}
			order, err := d.apiOrder(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			return api.OrderChange{Order: order}, nil
		})
	}
}

// unpaidStep is an OrderService step that asks whether an unpaid order may
// go ahead.
type unpaidStep func(ctx context.Context, tx pgx.Tx, id uuid.UUID, unpaid app.UnpaidPolicy, actor app.Actor) (*domain.Order, error)

// apiOrderUnpaidStep answers a step whose optional body may say
// allow_unpaid. Without it an unpaid order is refused.
func (d *Deps) apiOrderUnpaidStep(step unpaidStep) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := apiPathID(r)
		if err != nil {
			Error(w, r, err)
			return
		}
		var body api.OrderStepRequest
		d.apiWrite(w, r, &body, func(ctx context.Context, tx pgx.Tx) (api.Result, error) {
			unpaid := app.RefuseUnpaid
			if body.AllowUnpaid {
				unpaid = app.AllowUnpaid
			}
			if _, err := step(ctx, tx, id, unpaid, staffActor(r)); err != nil {
				return nil, err
			}
			order, err := d.apiOrder(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			return api.OrderChange{Order: order}, nil
		})
	}
}

// handleAPIOrdersNote is POST /api/v1/orders/{id}/note.
func (d *Deps) handleAPIOrdersNote(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r)
	if err != nil {
		Error(w, r, err)
		return
	}
	var body api.OrderNoteRequest
	d.apiWrite(w, r, &body, func(ctx context.Context, tx pgx.Tx) (api.Result, error) {
		if body.InternalNote == nil {
			return nil, badParam(`orders.note needs internal_note; send "" to clear the note`)
		}
		if _, err := d.OrderService.SetOrderInternalNote(ctx, tx, id, *body.InternalNote, staffActor(r)); err != nil {
			return nil, err
		}
		order, err := d.apiOrder(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		return api.OrderChange{Order: order}, nil
	})
}

// handleAPIOrdersPicks is GET /api/v1/orders/{id}/picks.
func (d *Deps) handleAPIOrdersPicks(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r)
	if err != nil {
		Error(w, r, err)
		return
	}
	var picks api.OrderPicks
	if err := store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
		var txErr error
		picks, txErr = d.apiOrderPicks(r.Context(), tx, id)
		return txErr
	}); err != nil {
		Error(w, r, err)
		return
	}
	JSON(w, http.StatusOK, picks)
}

// handleAPIOrdersSavePicks is POST
// /api/v1/orders/{id}/line-items/{line_item_id}/picks. The service checks
// the count and that each coffee is one the line allows.
func (d *Deps) handleAPIOrdersSavePicks(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r)
	if err != nil {
		Error(w, r, err)
		return
	}
	lineItemID, err := uuid.Parse(r.PathValue("line_item_id"))
	if err != nil {
		Error(w, r, errAPINotFound)
		return
	}
	var body api.OrderPicksRequest
	d.apiWrite(w, r, &body, func(ctx context.Context, tx pgx.Tx) (api.Result, error) {
		productIDs := make([]uuid.UUID, 0, len(body.ProductIDs))
		for _, s := range body.ProductIDs {
			pid, err := uuid.Parse(s)
			if err != nil {
				return nil, badParam("product_ids: %q is not a product id", s)
			}
			productIDs = append(productIDs, pid)
		}
		if err := d.DealersChoiceService.SavePicks(ctx, tx, id, lineItemID, productIDs, staffActor(r)); err != nil {
			return nil, err
		}
		return d.apiOrderPicks(ctx, tx, id)
	})
}

// apiOrderPicks is every dealer's choice line on the order, as the order
// page's Dealer's choice panel draws it.
func (d *Deps) apiOrderPicks(ctx context.Context, tx pgx.Tx, id uuid.UUID) (api.OrderPicks, error) {
	order, err := d.OrderService.GetOrderAsStaff(ctx, tx, id)
	if err != nil {
		return api.OrderPicks{}, err
	}
	items, err := d.OrderService.ListLineItems(ctx, tx, id)
	if err != nil {
		return api.OrderPicks{}, err
	}
	plans, err := d.DealersChoiceService.PlanOrderPicks(ctx, tx, order, items)
	if err != nil {
		return api.OrderPicks{}, err
	}
	out := api.OrderPicks{OrderID: id.String(), Lines: make([]api.PickLine, 0, len(plans))}
	for _, p := range plans {
		line := api.PickLine{
			LineItemID:   p.LineItemID.String(),
			Required:     p.Required,
			ExcludeDecaf: p.Rule.ExcludeDecaf,
			Confirmed:    p.Confirmed,
			Selected:     pickIDs(p.Selected),
			Suggested:    pickIDs(p.Suggested),
			Options:      make([]api.PickOption, 0, len(p.Options)),
		}
		for _, o := range p.Options {
			line.Options = append(line.Options, api.PickOption{ProductID: o.ProductID.String(), Title: o.Title, IsDecaf: o.IsDecaf})
		}
		if p.Previous != nil {
			line.Previous = &api.PreviousPicks{
				OrderID: p.Previous.OrderID.String(), OrderNumber: p.Previous.OrderNumber,
				PlacedAt: utc(p.Previous.PlacedAt), Titles: p.Previous.Titles,
			}
		}
		out.Lines = append(out.Lines, line)
	}
	return out, nil
}

// pickIDs is ids as strings, "" for uuid.Nil (nothing to suggest).
func pickIDs(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		if id != uuid.Nil {
			out[i] = id.String()
		}
	}
	return out
}

// handleAPIOrdersMarkPaid is POST /api/v1/orders/{id}/mark-paid: the agent
// has checked the order's invoice in QuickBooks and found it paid. Hiri takes
// its word, recording the invoice it cites.
func (d *Deps) handleAPIOrdersMarkPaid(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r)
	if err != nil {
		Error(w, r, err)
		return
	}
	var body api.OrderMarkPaidRequest
	d.apiWrite(w, r, &body, func(ctx context.Context, tx pgx.Tx) (api.Result, error) {
		if body.QBInvoiceNumber == nil || strings.TrimSpace(*body.QBInvoiceNumber) == "" {
			return nil, badParam("orders.mark_paid needs qb_invoice_number: the QuickBooks invoice you found paid")
		}
		invoice := strings.TrimSpace(*body.QBInvoiceNumber)
		if len(invoice) > api.MaxQBInvoiceNumberLen {
			return nil, badParam("qb_invoice_number is at most %d characters", api.MaxQBInvoiceNumberLen)
		}
		if body.SendConfirmation == nil {
			return nil, badParam("orders.mark_paid needs send_confirmation: true emails the customer, false does not")
		}
		if _, err := d.OrderService.MarkWholesaleOrderPaid(ctx, tx, id, *body.SendConfirmation, invoice, staffActor(r)); err != nil {
			return nil, err
		}
		order, err := d.apiOrder(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		return api.OrderChange{Order: order}, nil
	})
}
