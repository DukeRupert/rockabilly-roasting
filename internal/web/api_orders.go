package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
)

// handleAPIOrdersList is GET /api/v1/orders.
func (d *Deps) handleAPIOrdersList(w http.ResponseWriter, r *http.Request) {
	limit, offset := apiPage(r)
	f := store.OrderFilter{Limit: limit, Offset: offset, Search: queryString(r, "search")}
	if v := queryString(r, "channel"); v != "" {
		c := domain.OrderChannel(v)
		f.Channel = &c
	}
	if v := queryString(r, "status"); v != "" {
		s := domain.OrderStatus(v)
		f.Status = &s
	}
	if v := queryString(r, "payment_status"); v != "" {
		f.PaymentStatuses = []domain.PaymentStatus{domain.PaymentStatus(v)}
	}
	if v := queryString(r, "fulfillment_status"); v != "" {
		s := domain.FulfillmentStatus(v)
		f.FulfillmentStatus = &s
	}
	if v := queryString(r, "shipping_method"); v != "" {
		m := domain.ShippingMethod(v)
		f.ShippingMethod = &m
	}
	customerID, err := queryUUID(r, "customer_id")
	if err != nil {
		Error(w, r, err)
		return
	}
	f.CustomerID = customerID

	ctx := r.Context()
	var items []api.OrderSummary
	var total int
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		orders, txErr := d.OrderService.ListOrders(ctx, tx, f)
		if txErr != nil {
			return txErr
		}
		if total, txErr = d.OrderService.CountOrders(ctx, tx, f); txErr != nil {
			return txErr
		}
		names := customerNames{d: d}
		items = make([]api.OrderSummary, 0, len(orders))
		for i := range orders {
			name, txErr := names.of(ctx, tx, orders[i].CustomerID)
			if txErr != nil {
				return txErr
			}
			items = append(items, apiOrderSummary(&orders[i], name))
		}
		return nil
	}); err != nil {
		Error(w, r, err)
		return
	}
	JSON(w, http.StatusOK, api.List[api.OrderSummary]{Items: items, Total: total, Limit: limit, Offset: offset})
}

// handleAPIOrdersGet is GET /api/v1/orders/{id}: the order with its
// customer, its lines named as the order page names them, its adjustments
// and shipments, and its QuickBooks invoice.
func (d *Deps) handleAPIOrdersGet(w http.ResponseWriter, r *http.Request) {
	id, err := apiPathID(r)
	if err != nil {
		Error(w, r, err)
		return
	}
	ctx := r.Context()
	var out api.Order
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		out, txErr = d.apiOrder(ctx, tx, id)
		return txErr
	}); err != nil {
		Error(w, r, err)
		return
	}
	JSON(w, http.StatusOK, out)
}

// apiOrder is order id as orders.get answers it, read in tx: a write answers
// with it too, so a dry run shows what the write would leave.
func (d *Deps) apiOrder(ctx context.Context, tx pgx.Tx, id uuid.UUID) (api.Order, error) {
	order, err := d.OrderService.GetOrderAsStaff(ctx, tx, id)
	if err != nil {
		return api.Order{}, err
	}
	lines, err := d.OrderService.ListLineItems(ctx, tx, id)
	if err != nil {
		return api.Order{}, err
	}
	adjustments, err := d.OrderService.ListAdjustments(ctx, tx, id)
	if err != nil {
		return api.Order{}, err
	}
	shipments, err := d.FulfillmentService.ListShipmentsByOrder(ctx, tx, id)
	if err != nil {
		return api.Order{}, err
	}
	var customer *domain.Customer
	if order.CustomerID != nil {
		customer, err = d.CustomerService.GetCustomer(ctx, tx, *order.CustomerID)
		if err != nil && !errors.Is(err, app.ErrCustomerNotFound) {
			return api.Order{}, err
		}
	}

	name := "Guest"
	var apiCustomer *api.OrderCustomer
	if customer != nil {
		name = customerDisplayName(customer)
		apiCustomer = &api.OrderCustomer{
			ID: customer.ID.String(), Name: name, Email: customer.Email,
			AccountType: string(customer.AccountType), CompanyName: customer.CompanyName,
			PaymentTermsDays: customer.PaymentTermsDays,
		}
	}

	out := api.Order{
		OrderSummary:          apiOrderSummary(order, name),
		Customer:              apiCustomer,
		SubscriptionID:        idString(order.SubscriptionID),
		CustomerPONumber:      order.CustomerPONumber,
		TaxExempt:             order.TaxExempt,
		Notes:                 order.Notes,
		InternalNote:          order.InternalNote,
		RequestedDeliveryDate: utcPtr(order.RequestedDeliveryDate),
		ScheduledDeliveryDate: apiDay(order.ScheduledDeliveryDate),
		LineItems:             make([]api.LineItem, 0, len(lines)),
		Adjustments:           make([]api.Adjustment, 0, len(adjustments)),
		Shipments:             make([]api.Shipment, 0, len(shipments)),
		CreatedAt:             utc(order.CreatedAt),
		UpdatedAt:             utc(order.UpdatedAt),
	}
	// The invoice, as the order page shows it: its QuickBooks ids once it
	// has them, and the due date while the order is billed on terms
	// (app.InvoiceDueDate, the day the invoice itself carries).
	onTerms := order.Channel == domain.OrderChannelWholesale && (order.PaymentStatus == domain.PaymentStatusPendingInvoice ||
		order.PaymentStatus == domain.PaymentStatusInvoiced ||
		order.PaymentStatus == domain.PaymentStatusPartiallyPaid ||
		order.PaymentStatus == domain.PaymentStatusOverdue)
	if order.QBInvoiceID != nil || onTerms {
		out.Invoice = &api.OrderInvoice{
			QBInvoiceID: order.QBInvoiceID,
			Number:      order.QBInvoiceNo,
			SyncedAt:    utcPtr(order.QBSyncedAt),
		}
		if onTerms && customer != nil {
			due := app.InvoiceDueDate(order.PlacedAt, app.EffectivePaymentTermsDays(customer), d.MerchantTZ).Format("2006-01-02")
			out.Invoice.DueDate = &due
		}
	}

	labels := map[uuid.UUID]map[uuid.UUID]string{}
	for _, l := range lines {
		line := api.LineItem{
			ID: l.ID.String(), VariantID: l.VariantID.String(), Quantity: l.Quantity,
			UnitPriceCents: l.UnitPrice, SubtotalCents: l.Subtotal, DiscountCents: l.DiscountTotal,
			TaxCents: l.TaxTotal, TotalCents: l.Total,
		}
		if err := d.nameAPILine(ctx, tx, &line, l.VariantID, labels); err != nil {
			return api.Order{}, err
		}
		out.LineItems = append(out.LineItems, line)
	}
	for _, a := range adjustments {
		out.Adjustments = append(out.Adjustments, api.Adjustment{
			ID: a.ID.String(), LineItemID: idString(a.LineItemID), Label: a.Label,
			AmountCents: a.Amount, SourceType: a.SourceType,
		})
	}
	for _, s := range shipments {
		out.Shipments = append(out.Shipments, api.Shipment{
			ID: s.ID.String(), Status: string(s.Status), Provider: s.Provider, Carrier: s.CarrierName,
			Service: s.ServiceName, TrackingNumber: s.TrackingNumber, LabelCostCents: s.LabelCostCents,
			LabelCurrency: s.LabelCurrency, WeightOz: s.WeightOz, RefundStatus: string(s.RefundStatus),
			CreatedAt: utc(s.CreatedAt), ShippedAt: utcPtr(s.ShippedAt), DeliveredAt: utcPtr(s.DeliveredAt),
			RefundedAt: utcPtr(s.RefundedAt),
		})
	}
	return out, nil
}

// nameAPILine fills a line's product title, SKU and variant label, as the
// order page shows them. A variant or product since deleted leaves them
// empty rather than failing the order. labels caches each product's option
// value names.
func (d *Deps) nameAPILine(ctx context.Context, tx pgx.Tx, line *api.LineItem, variantID uuid.UUID, labels map[uuid.UUID]map[uuid.UUID]string) error {
	variant, err := d.CatalogService.GetVariant(ctx, tx, variantID)
	if errors.Is(err, app.ErrVariantNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	line.SKU = variant.SKU
	product, err := d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
	if errors.Is(err, app.ErrProductNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	line.ProductTitle = product.Title
	names, ok := labels[product.ID]
	if !ok {
		if names, err = d.optionValueNames(ctx, tx, product.ID); err != nil {
			return err
		}
		labels[product.ID] = names
	}
	line.VariantLabel, err = buildVariantLabel(ctx, tx, d, variantID, names)
	return err
}

// optionValueNames is every option value of a product, by id.
func (d *Deps) optionValueNames(ctx context.Context, tx pgx.Tx, productID uuid.UUID) (map[uuid.UUID]string, error) {
	names := map[uuid.UUID]string{}
	opts, err := d.CatalogService.ListProductOptions(ctx, tx, productID)
	if err != nil {
		return nil, err
	}
	for _, opt := range opts {
		vals, err := d.CatalogService.ListProductOptionValues(ctx, tx, opt.ID)
		if err != nil {
			return nil, err
		}
		for _, v := range vals {
			names[v.ID] = v.Value
		}
	}
	return names, nil
}

// customerNames looks up each customer's display name once per request.
type customerNames struct {
	d     *Deps
	names map[uuid.UUID]string
}

// of is the name an order's customer goes by in the admin; "Guest" for an
// order with none, or whose customer is gone.
func (c *customerNames) of(ctx context.Context, tx pgx.Tx, id *uuid.UUID) (string, error) {
	if id == nil {
		return "Guest", nil
	}
	if n, ok := c.names[*id]; ok {
		return n, nil
	}
	if c.names == nil {
		c.names = map[uuid.UUID]string{}
	}
	name := "Guest"
	cust, err := c.d.CustomerService.GetCustomer(ctx, tx, *id)
	if err != nil && !errors.Is(err, app.ErrCustomerNotFound) {
		return "", err
	}
	if cust != nil {
		name = customerDisplayName(cust)
	}
	c.names[*id] = name
	return name, nil
}

func apiOrderSummary(o *domain.Order, customerName string) api.OrderSummary {
	return api.OrderSummary{
		ID: o.ID.String(), Number: o.Number, Channel: string(o.Channel),
		CustomerID: idString(o.CustomerID), CustomerName: customerName,
		Status: string(o.Status), PaymentStatus: string(o.PaymentStatus), FulfillmentStatus: string(o.FulfillmentStatus),
		ShippingMethod: string(o.ShippingMethod), Currency: o.CurrencyCode,
		SubtotalCents: o.Subtotal, DiscountCents: o.DiscountTotal, ShippingCents: o.ShippingTotal,
		TaxCents: o.TaxTotal, TotalCents: o.Total, PlacedAt: utc(o.PlacedAt),
	}
}

// apiDay is a SQL date column as its calendar day, YYYY-MM-DD. The column
// round-trips as midnight UTC; formatting it in UTC keeps that day, where a
// zone conversion would move it to the day before.
func apiDay(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format("2006-01-02")
	return &s
}
