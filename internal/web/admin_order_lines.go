package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/admin"
)

// Staff changing an unpaid order's lines and money: GET shows the form, POST either
// reviews the proposal (intent=review) or saves what was reviewed
// (intent=save). All the rules live in app.OrderRevisionService; these only
// move the form in and the page out.

// handleAdminOrderLinesEdit renders the form for an order's lines.
func (d *Deps) handleAdminOrderLinesEdit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orderID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var props admin.OrderLinesEditProps
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		props, txErr = d.orderLinesProps(r, tx, orderID, nil)
		return txErr
	})
	if err != nil {
		d.orderLinesRefused(w, r, orderID, err)
		return
	}
	d.renderOrderLines(w, r, props)
}

// handleAdminOrderLinesSubmit reviews or saves a revision.
func (d *Deps) handleAdminOrderLinesSubmit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orderID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		Error(w, r, err)
		return
	}

	rows, revs, parseErr := parseOrderLinesForm(r)
	shipping, discount := r.PostFormValue("shipping"), r.PostFormValue("discount")
	var money app.RevisionMoney
	var ok bool
	if money.Shipping, ok = parseTypedDollars(shipping); !ok {
		parseErr = dollarsMessage
	}
	if money.Discount, ok = parseTypedDollars(discount); !ok {
		parseErr = dollarsMessage
	}
	save := r.PostFormValue("intent") == "save"
	notify := r.PostFormValue("notify") != ""
	formErr := parseErr

	if save && parseErr == "" {
		var plan *app.LineRevisionPlan
		err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			var txErr error
			plan, txErr = d.OrderRevisionService.ApplyRevision(ctx, tx, orderID, money, revs, r.PostFormValue("fingerprint"), notify, staffActor(r))
			return txErr
		})
		if err == nil {
			flash := "Order saved. New total " + formatCentsPlain(plan.Total) + "."
			if notify {
				flash += " The customer will be emailed the updated order."
			}
			http.Redirect(w, r, "/admin/orders/"+orderID.String()+"?flash="+url.QueryEscape(flash), http.StatusSeeOther)
			return
		}
		if !isOrderRevisionFormError(err) {
			d.orderLinesRefused(w, r, orderID, err)
			return
		}
		// A refusal staff can fix on this page: show it with a fresh review,
		// so a stale save turns straight into the new numbers.
		formErr = err.Error()
	}

	var props admin.OrderLinesEditProps
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		props, txErr = d.orderLinesProps(r, tx, orderID, rows)
		if txErr != nil || parseErr != "" {
			// An unreadable form has nothing to price.
			return txErr
		}
		plan, planErr := d.OrderRevisionService.PlanRevision(ctx, tx, orderID, money, revs)
		if planErr != nil {
			if isOrderRevisionFormError(planErr) {
				if formErr == "" {
					formErr = planErr.Error()
				}
				return nil
			}
			return planErr
		}
		props.Plan = orderLinesPlanView(plan)
		return nil
	})
	if err != nil {
		d.orderLinesRefused(w, r, orderID, err)
		return
	}
	props.Error = formErr
	props.Shipping, props.Discount = shipping, discount
	d.renderOrderLines(w, r, props)
}

// isOrderRevisionFormError reports whether err is a refusal the staff member
// can correct on the form, as opposed to the order having moved on.
func isOrderRevisionFormError(err error) bool {
	for _, e := range []error{
		app.ErrOrderRevisionEmpty,
		app.ErrOrderRevisionDuplicate,
		app.ErrOrderRevisionQuantity,
		app.ErrOrderRevisionVariant,
		app.ErrOrderRevisionNoChange,
		app.ErrOrderRevisionStale,
		app.ErrOrderAmount,
		app.ErrOrderDiscountTooBig,
		app.ErrOrderDiscountWholesale,
		app.ErrLineItemNotInOrder,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// orderLinesRefused sends staff back to the order when it can no longer be
// revised, and hands everything else to the usual error response.
func (d *Deps) orderLinesRefused(w http.ResponseWriter, r *http.Request, orderID uuid.UUID, err error) {
	switch {
	case errors.Is(err, app.ErrOrderNotFound):
		http.NotFound(w, r)
	case errors.Is(err, app.ErrOrderNotRevisable):
		http.Redirect(w, r, "/admin/orders/"+orderID.String()+"?flash="+url.QueryEscape("This order can no longer be edited."), http.StatusSeeOther)
	default:
		Error(w, r, err)
	}
}

func (d *Deps) renderOrderLines(w http.ResponseWriter, r *http.Request, props admin.OrderLinesEditProps) {
	props.StaffName, props.StaffRole = staffNameRole(r)
	w.Header().Set("Vary", "HX-Request")
	if IsHTMX(r) {
		admin.OrderLinesEditContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	admin.OrderLinesEdit(props).Render(r.Context(), w) //nolint:errcheck
}

// orderLinesProps builds the page. rows is the submitted form, or nil to start
// from the order's current lines.
func (d *Deps) orderLinesProps(r *http.Request, tx pgx.Tx, orderID uuid.UUID, rows []admin.OrderLinesEditRow) (admin.OrderLinesEditProps, error) {
	ctx := r.Context()
	catalog, err := d.OrderRevisionService.RevisionCatalog(ctx, tx, orderID)
	if err != nil {
		return admin.OrderLinesEditProps{}, err
	}
	order, err := d.OrderService.GetOrderAsStaff(ctx, tx, orderID)
	if err != nil {
		return admin.OrderLinesEditProps{}, err
	}
	lines, err := d.OrderService.ListLineItems(ctx, tx, orderID)
	if err != nil {
		return admin.OrderLinesEditProps{}, err
	}

	props := admin.OrderLinesEditProps{Order: order, Catalog: orderLinesCatalog(catalog)}
	if order.CustomerID != nil {
		if c, cErr := d.CustomerService.GetCustomer(ctx, tx, *order.CustomerID); cErr == nil {
			props.CustomerName = orderLinesCustomerName(c)
		}
	}

	byProduct := map[uuid.UUID][]admin.SiblingVariant{}
	titles := map[uuid.UUID]string{}
	for i, p := range catalog {
		byProduct[p.ID] = props.Catalog[i].Variants
		titles[p.ID] = p.Title
	}

	// Each existing line offers the sizes and grinds of its own coffee. A
	// line whose variant can no longer be ordered keeps it as an option, so
	// leaving the line alone stays possible.
	submitted := map[string]admin.OrderLinesEditRow{}
	var added []admin.OrderLinesEditRow
	for _, row := range rows {
		if row.LineItemID == "" {
			added = append(added, row)
			continue
		}
		submitted[row.LineItemID] = row
	}
	for _, li := range lines {
		variant, vErr := d.CatalogService.GetVariant(ctx, tx, li.VariantID)
		if vErr != nil {
			return admin.OrderLinesEditProps{}, vErr
		}
		title := titles[variant.ProductID]
		if title == "" {
			if p, pErr := d.CatalogService.GetProduct(ctx, tx, variant.ProductID); pErr == nil {
				title = p.Title
			}
		}
		opts := byProduct[variant.ProductID]
		if !siblingHas(opts, li.VariantID) {
			opts = append([]admin.SiblingVariant{{ID: li.VariantID, Label: variant.SKU + " (current, no longer offered)", Price: li.UnitPrice}}, opts...)
		}
		row := admin.OrderLinesEditRow{
			LineItemID:   li.ID.String(),
			ProductTitle: title,
			VariantID:    li.VariantID.String(),
			Quantity:     strconv.Itoa(li.Quantity),
			CurrentPrice: li.UnitPrice,
			Options:      opts,
		}
		if s, ok := submitted[row.LineItemID]; ok {
			row.VariantID, row.Quantity, row.UnitPrice, row.Remove = s.VariantID, s.Quantity, s.UnitPrice, s.Remove
		}
		props.Rows = append(props.Rows, row)
	}
	props.Rows = append(props.Rows, added...)
	return props, nil
}

// orderLinesCatalog is the add-a-line picker's choices.
func orderLinesCatalog(products []app.RevisionProduct) []admin.OrderLinesProduct {
	out := make([]admin.OrderLinesProduct, 0, len(products))
	for _, p := range products {
		opts := make([]admin.SiblingVariant, 0, len(p.Variants))
		for _, v := range p.Variants {
			opts = append(opts, admin.SiblingVariant{ID: v.ID, Label: v.Label, Price: v.UnitPrice})
		}
		out = append(out, admin.OrderLinesProduct{Title: p.Title, Variants: opts})
	}
	return out
}

const dollarsMessage = "Enter prices in dollars, like 18.00."

// parseTypedDollars reads an amount staff may leave blank: nil when they did.
func parseTypedDollars(s string) (*int, bool) {
	if strings.TrimSpace(s) == "" {
		return nil, true
	}
	cents, ok := parseDollars(s)
	if !ok {
		return nil, false
	}
	return &cents, true
}

func siblingHas(opts []admin.SiblingVariant, id uuid.UUID) bool {
	for _, o := range opts {
		if o.ID == id {
			return true
		}
	}
	return false
}

func orderLinesCustomerName(c *domain.Customer) string {
	if c.CompanyName != nil && *c.CompanyName != "" {
		return *c.CompanyName
	}
	name := strings.TrimSpace(c.FirstName + " " + c.LastName)
	if name == "" {
		return c.Email
	}
	return name
}

// parseOrderLinesForm reads the parallel line_id / variant_id / quantity /
// unit_price fields, one set per row, plus the remove checkboxes keyed by line id. It
// returns the rows to redisplay, the revision to price, and a message when the
// form itself cannot be read. A row with no line id and no coffee is the blank
// add row, and is skipped.
func parseOrderLinesForm(r *http.Request) ([]admin.OrderLinesEditRow, []app.OrderLineRevision, string) {
	ids := r.PostForm["line_id"]
	variants := r.PostForm["variant_id"]
	qtys := r.PostForm["quantity"]
	prices := r.PostForm["unit_price"]
	if len(variants) != len(ids) || len(qtys) != len(ids) || len(prices) != len(ids) {
		return nil, nil, "The form came back incomplete. Reload the page and try again."
	}
	remove := map[string]bool{}
	for _, id := range r.PostForm["remove"] {
		remove[id] = true
	}

	var rows []admin.OrderLinesEditRow
	var revs []app.OrderLineRevision
	msg := ""
	for i := range ids {
		row := admin.OrderLinesEditRow{
			LineItemID: strings.TrimSpace(ids[i]),
			VariantID:  strings.TrimSpace(variants[i]),
			Quantity:   strings.TrimSpace(qtys[i]),
			UnitPrice:  strings.TrimSpace(prices[i]),
		}
		if row.LineItemID == "" && row.VariantID == "" {
			continue
		}
		row.Remove = row.LineItemID != "" && remove[row.LineItemID]
		rows = append(rows, row)

		var rev app.OrderLineRevision
		if row.LineItemID != "" {
			id, err := uuid.Parse(row.LineItemID)
			if err != nil {
				msg = "The form came back incomplete. Reload the page and try again."
				continue
			}
			rev.LineItemID = &id
		}
		if row.Remove {
			revs = append(revs, rev)
			revs[len(revs)-1].Remove = true
			continue
		}
		vid, err := uuid.Parse(row.VariantID)
		if err != nil {
			msg = "Pick a size and grind for every line."
			continue
		}
		qty, err := strconv.Atoi(row.Quantity)
		if err != nil {
			msg = app.ErrOrderRevisionQuantity.Error()
			continue
		}
		price, ok := parseTypedDollars(row.UnitPrice)
		if !ok {
			msg = dollarsMessage
			continue
		}
		rev.VariantID, rev.Quantity, rev.UnitPrice = vid, qty, price
		revs = append(revs, rev)
	}
	return rows, revs, msg
}

func orderLinesPlanView(p *app.LineRevisionPlan) *admin.OrderLinesPlanView {
	v := &admin.OrderLinesPlanView{
		Subtotal:    p.Subtotal,
		Discount:    p.Discount,
		Shipping:    p.Shipping,
		Tax:         p.TaxTotal,
		Total:       p.Total,
		OldTotal:    p.Order.Total,
		Warnings:    p.Warnings,
		Fingerprint: p.Fingerprint,
		HasChanges:  p.HasChanges(),
	}
	for _, l := range p.Lines {
		pl := admin.OrderLinesPlanLine{
			Label:     l.Label,
			SKU:       l.SKU,
			Change:    string(l.Change),
			Quantity:  l.Quantity,
			UnitPrice: l.UnitPrice,
			Total:     l.Total,
		}
		if l.Before != nil {
			pl.BeforeLabel = l.BeforeLabel
			pl.BeforeQty = l.Before.Quantity
			pl.BeforeUnit = l.Before.UnitPrice
			pl.BeforeTotal = l.Before.Total
		}
		v.Lines = append(v.Lines, pl)
	}
	return v
}
