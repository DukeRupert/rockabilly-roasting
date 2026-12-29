package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/admin"
)

// Staff typing in an order a customer gave them: GET first finds the customer,
// then shows the form (?customer=, or ?new=1 for someone not on file). POST
// either reviews it (intent=review) or saves what was reviewed (intent=save).
// All the rules live in app.OrderEntryService.

// customerSearchLimit is how many matches the customer search shows.
const customerSearchLimit = 10

func (d *Deps) handleAdminOrderNew(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	form := admin.OrderNewForm{
		Ref:     app.NewOrderEntryRef(),
		Channel: q.Get("channel"),
	}
	if raw := q.Get("customer"); raw != "" {
		if _, err := uuid.Parse(raw); err != nil {
			http.NotFound(w, r)
			return
		}
		form.CustomerID = raw
	} else if q.Get("new") == "" {
		d.renderOrderNew(w, r, admin.OrderNewProps{})
		return
	}

	var props admin.OrderNewProps
	err := store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
		var txErr error
		props, txErr = d.orderNewProps(r.Context(), tx, form)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}
	d.renderOrderNew(w, r, props)
}

// handleAdminOrderNewCustomers answers the customer search on the new-order
// page with a list of links, or nothing for a blank query.
func (d *Deps) handleAdminOrderNewCustomers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	var matches []admin.OrderNewCustomer
	if query != "" {
		err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			customers, txErr := d.CustomerService.ListCustomers(ctx, tx, store.CustomerFilter{Search: query, Limit: customerSearchLimit})
			for i := range customers {
				matches = append(matches, orderNewCustomer(&customers[i]))
			}
			return txErr
		})
		if err != nil {
			Error(w, r, err)
			return
		}
	}
	admin.OrderNewCustomerResults(matches, query).Render(ctx, w) //nolint:errcheck
}

// handleAdminOrderCreate reviews or saves the order.
func (d *Deps) handleAdminOrderCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	form, entry, formErr := parseOrderNewForm(r)

	if formErr == "" && r.PostFormValue("intent") == "save" {
		var order *domain.Order
		err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			var txErr error
			order, txErr = d.OrderEntryService.CreateEntry(ctx, tx, entry, r.PostFormValue("fingerprint"), staffActor(r))
			if txErr != nil {
				return txErr
			}
			if order.PaymentStatus == domain.PaymentStatusPendingInvoice {
				return d.enqueueWholesaleInvoice(ctx, tx, order.ID, *order.CustomerID)
			}
			return nil
		})
		switch {
		case err == nil:
			flash := "Order saved."
			if entry.Notify {
				flash += " The customer will be emailed a confirmation."
			}
			http.Redirect(w, r, "/admin/orders/"+order.ID.String()+"?flash="+url.QueryEscape(flash), http.StatusSeeOther)
			return
		case errors.Is(err, app.ErrOrderEntryDuplicate):
			d.redirectToSavedEntry(w, r, entry.Number())
			return
		case !isOrderEntryFormError(err):
			Error(w, r, err)
			return
		}
		// A refusal staff can fix on this page: show it with a fresh review.
		formErr = orderEntryMessage(err)
	}

	var props admin.OrderNewProps
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		if props, txErr = d.orderNewProps(ctx, tx, form); txErr != nil || (formErr != "" && len(entry.Lines) == 0) {
			return txErr
		}
		plan, planErr := d.OrderEntryService.PlanEntry(ctx, tx, entry)
		if planErr != nil {
			if !isOrderEntryFormError(planErr) {
				return planErr
			}
			if formErr == "" {
				formErr = orderEntryMessage(planErr)
			}
			return nil
		}
		props.Plan = orderNewPlanView(plan)
		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}
	props.Error = formErr
	d.renderOrderNew(w, r, props)
}

// redirectToSavedEntry answers a second save of one form with the order the
// first save made.
func (d *Deps) redirectToSavedEntry(w http.ResponseWriter, r *http.Request, number string) {
	ctx := r.Context()
	var order *domain.Order
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		order, txErr = d.OrderService.GetOrderByNumberAsStaff(ctx, tx, number)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}
	flash := "This order was already saved, so nothing was added. For another order, start a new one."
	http.Redirect(w, r, "/admin/orders/"+order.ID.String()+"?flash="+url.QueryEscape(flash), http.StatusSeeOther)
}

// isOrderEntryFormError reports whether err is a refusal the staff member can
// correct on the form.
func isOrderEntryFormError(err error) bool {
	for _, e := range []error{
		app.ErrCartEmpty,
		app.ErrOrderRevisionDuplicate,
		app.ErrOrderRevisionQuantity,
		app.ErrOrderRevisionVariant,
		app.ErrOrderAmount,
		app.ErrOrderDiscountTooBig,
		app.ErrOrderDiscountWholesale,
		app.ErrOrderEntryCustomer,
		app.ErrOrderEntryCustomerExists,
		app.ErrOrderEntryPayment,
		app.ErrOrderEntryNotWholesale,
		app.ErrOrderEntryTaxWholesale,
		app.ErrOrderEntryShopAddress,
		app.ErrOrderEntryNoAddress,
		app.ErrOrderEntryStale,
		app.ErrAddressNotFound,
		app.ErrAddressIncomplete,
		app.ErrInvalidPostalCode,
		app.ErrFulfillmentUnavailable,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// orderEntryMessage words a refusal for staff where the sentinel's own text was
// written for a shopper.
func orderEntryMessage(err error) string {
	switch {
	case errors.Is(err, app.ErrCartEmpty):
		return "Add at least one item."
	case errors.Is(err, app.ErrFulfillmentUnavailable):
		return "Local delivery isn't offered for that ZIP code. Choose shipping or pickup."
	case errors.Is(err, app.ErrAddressIncomplete):
		return "The address needs a street, city, state and ZIP code."
	}
	msg := err.Error()
	return strings.ToUpper(msg[:1]) + msg[1:] + "."
}

// parseOrderNewForm reads the form: as typed to redisplay, as an order to
// price, and a message when a field cannot be read.
func parseOrderNewForm(r *http.Request) (admin.OrderNewForm, app.OrderEntry, string) {
	field := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	form := admin.OrderNewForm{
		Ref:                   field("ref"),
		CustomerID:            field("customer_id"),
		Email:                 field("customer_email"),
		FirstName:             field("customer_first_name"),
		LastName:              field("customer_last_name"),
		Channel:               field("channel"),
		Method:                field("fulfillment_method"),
		Address:               field("address"),
		ShipFirstName:         field("ship_first_name"),
		ShipLastName:          field("ship_last_name"),
		ShipCompany:           field("ship_company"),
		ShipLine1:             field("ship_line1"),
		ShipLine2:             field("ship_line2"),
		ShipCity:              field("ship_city"),
		ShipState:             field("ship_state"),
		ShipPostalCode:        field("ship_postal_code"),
		Shipping:              field("shipping"),
		Discount:              field("discount"),
		Tax:                   field("tax"),
		Paid:                  field("payment") == "paid",
		StripePaymentIntentID: field("stripe_payment_intent_id"),
		PONumber:              field("po_number"),
		Notes:                 field("notes"),
		Notify:                field("notify") != "",
	}

	entry := app.OrderEntry{
		Ref:                   form.Ref,
		Email:                 form.Email,
		FirstName:             form.FirstName,
		LastName:              form.LastName,
		Channel:               domain.OrderChannel(form.Channel),
		Method:                domain.ShippingMethod(form.Method),
		ShopAddress:           form.Address == admin.OrderNewAddressShop,
		Paid:                  form.Paid,
		StripePaymentIntentID: form.StripePaymentIntentID,
		PONumber:              form.PONumber,
		Notes:                 form.Notes,
		Notify:                form.Notify,
	}

	rows, revs, msg := parseOrderLinesForm(r)
	form.Rows = rows
	for _, rev := range revs {
		if rev.LineItemID != nil {
			msg = "The form came back incomplete. Reload the page and try again."
			continue
		}
		entry.Lines = append(entry.Lines, app.OrderEntryLine{VariantID: rev.VariantID, Quantity: rev.Quantity, UnitPrice: rev.UnitPrice})
	}

	if form.CustomerID != "" {
		id, err := uuid.Parse(form.CustomerID)
		if err != nil {
			// Nothing to show a form for; the chooser comes back.
			form.CustomerID = ""
			msg = app.ErrOrderEntryCustomer.Error()
		} else {
			entry.CustomerID = &id
		}
	}
	switch form.Address {
	case admin.OrderNewAddressShop:
	case admin.OrderNewAddressNew:
		entry.NewAddress = store.CreateAddressParams{
			FirstName:   form.ShipFirstName,
			LastName:    form.ShipLastName,
			Company:     optionalString(form.ShipCompany),
			Line1:       form.ShipLine1,
			Line2:       optionalString(form.ShipLine2),
			City:        form.ShipCity,
			State:       form.ShipState,
			PostalCode:  form.ShipPostalCode,
			CountryCode: "US",
		}
	default:
		if id, err := uuid.Parse(form.Address); err == nil {
			entry.AddressID = &id
		}
	}
	for _, m := range []struct {
		raw string
		to  **int
	}{{form.Shipping, &entry.Shipping}, {form.Discount, &entry.Discount}, {form.Tax, &entry.Tax}} {
		v, ok := parseTypedDollars(m.raw)
		if !ok {
			msg = dollarsMessage
		}
		*m.to = v
	}
	return form, entry, msg
}

func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func orderNewCustomer(c *domain.Customer) admin.OrderNewCustomer {
	return admin.OrderNewCustomer{
		ID:        c.ID,
		Name:      orderLinesCustomerName(c),
		Contact:   strings.TrimSpace(c.FirstName + " " + c.LastName),
		Email:     c.Email,
		Wholesale: c.IsApprovedWholesale(),
	}
}

// orderNewProps builds the form's page, filling in the choices a fresh form
// starts from.
func (d *Deps) orderNewProps(ctx context.Context, tx pgx.Tx, form admin.OrderNewForm) (admin.OrderNewProps, error) {
	props := admin.OrderNewProps{ShowForm: true}
	cfg, err := d.CheckoutService.GetShippingConfig(ctx, tx)
	if err != nil {
		return props, err
	}
	if cfg.OriginStreet1 != "" {
		props.ShopAddress = strings.Join([]string{cfg.OriginStreet1, cfg.OriginCity, cfg.OriginState + " " + cfg.OriginZip}, ", ")
	}

	var customer *domain.Customer
	if form.CustomerID != "" {
		id, err := uuid.Parse(form.CustomerID)
		if err != nil {
			return props, app.ErrCustomerNotFound
		}
		if customer, err = d.CustomerService.GetCustomer(ctx, tx, id); err != nil {
			return props, err
		}
		view := orderNewCustomer(customer)
		props.Customer = &view
		if props.Addresses, err = d.CustomerService.ListAddresses(ctx, tx, id); err != nil {
			return props, err
		}
	}

	wholesale := customer != nil && customer.IsApprovedWholesale()
	if !wholesale {
		form.Channel = string(domain.OrderChannelRetail)
	} else if form.Channel != string(domain.OrderChannelRetail) {
		form.Channel = string(domain.OrderChannelWholesale)
	}
	if form.Method == "" {
		form.Method = string(domain.ShippingMethodShipped)
		if customer != nil && customer.PreferredLocalFulfillment != nil {
			form.Method = string(*customer.PreferredLocalFulfillment)
		}
	}
	if form.Address == "" {
		form.Address = admin.OrderNewAddressNew
		for i, a := range props.Addresses {
			if i == 0 || a.IsDefault {
				form.Address = a.ID.String()
			}
		}
	}

	catalog, err := d.OrderEntryService.EntryCatalog(ctx, tx, customer, domain.OrderChannel(form.Channel))
	if err != nil {
		return props, err
	}
	props.Catalog = orderLinesCatalog(catalog)
	props.Form = form
	return props, nil
}

func orderNewPlanView(p *app.OrderEntryPlan) *admin.OrderLinesPlanView {
	v := &admin.OrderLinesPlanView{
		Subtotal:    p.Subtotal,
		Discount:    p.Discount,
		Shipping:    p.Shipping,
		Tax:         p.Tax,
		Total:       p.Total,
		Warnings:    p.Warnings,
		Fingerprint: p.Fingerprint,
		HasChanges:  true,
	}
	for _, l := range p.Lines {
		v.Lines = append(v.Lines, admin.OrderLinesPlanLine{
			Label:     l.Label,
			SKU:       l.SKU,
			Quantity:  l.Quantity,
			UnitPrice: l.UnitPrice,
			Total:     l.Total,
		})
	}
	return v
}

func (d *Deps) renderOrderNew(w http.ResponseWriter, r *http.Request, props admin.OrderNewProps) {
	props.StaffName, props.StaffRole = staffNameRole(r)
	w.Header().Set("Vary", "HX-Request")
	if IsHTMX(r) {
		admin.OrderNewContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	admin.OrderNew(props).Render(r.Context(), w) //nolint:errcheck
}
