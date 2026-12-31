package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/admin"
)

// handleAdminOrderList renders the retail (direct-to-consumer) orders list.
func (d *Deps) handleAdminOrderList(w http.ResponseWriter, r *http.Request) {
	d.renderOrderList(w, r, domain.OrderChannelRetail)
}

// handleAdminWholesaleOrderList renders the wholesale account orders list. It
// shares the retail list's machinery — same workflow buckets, search, and
// pagination — but scopes every query to the wholesale channel and links back
// to /admin/orders/wholesale.
func (d *Deps) handleAdminWholesaleOrderList(w http.ResponseWriter, r *http.Request) {
	d.renderOrderList(w, r, domain.OrderChannelWholesale)
}

// renderOrderList is the shared body for both order list pages. The channel
// scopes the listing, counts, and tab totals; it also selects the base path,
// page title, and active nav entry so the two pages stay independent.
func (d *Deps) renderOrderList(w http.ResponseWriter, r *http.Request, channel domain.OrderChannel) {
	ctx := r.Context()

	basePath := "/admin/orders"
	title := "Orders"
	subtitle := "Every order — search, look up, and manage the order lifecycle."
	if channel == domain.OrderChannelWholesale {
		basePath = "/admin/orders/wholesale"
		title = "Wholesale orders"
		subtitle = "Wholesale account orders — invoiced, with PO numbers and negotiated shipping."
	}

	q := r.URL.Query()
	view := normalizeOrderView(q.Get("view"))
	search := strings.TrimSpace(q.Get("q"))

	page := 1
	if p, err := strconv.Atoi(q.Get("page")); err == nil && p > 0 {
		page = p
	}

	sort := normalizeOrderSort(q.Get("sort"))
	payment := normalizeOrderPayment(q.Get("payment"))
	fulfillment := normalizeOrderFulfillment(q.Get("fulfillment"))
	dateRange := normalizeDateRange(q.Get("range"))
	from, to := listDateBounds(dateRange, q.Get("from"), q.Get("to"), d.MerchantTZ, time.Now())
	minTotal, minRaw := parseDollarFilter(q.Get("min"))
	maxTotal, maxRaw := parseDollarFilter(q.Get("max"))

	perPage := 25
	filter := store.OrderFilter{
		Channel:    &channel,
		Search:     search,
		Sort:       sort,
		PlacedFrom: from,
		PlacedTo:   to,
		TotalMin:   minTotal,
		TotalMax:   maxTotal,
		Limit:      perPage + 1,
		Offset:     (page - 1) * perPage,
	}
	applyOrderViewFilter(view, &filter)
	applyOrderStatusFilters(payment, fulfillment, &filter)

	var orders []domain.Order
	var rows []admin.OrderRow
	var totalCount int
	var counts store.OrderViewCounts
	var failedLabelIDs map[uuid.UUID]bool
	var suggestions []domain.Customer
	var pickupEnabled bool

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		orders, txErr = d.OrderService.ListOrders(ctx, tx, filter)
		if txErr != nil {
			return txErr
		}
		totalCount, txErr = d.OrderService.CountOrders(ctx, tx, filter)
		if txErr != nil {
			return txErr
		}
		counts, txErr = d.OrderService.CountOrdersByView(ctx, tx, search, &channel)
		if txErr != nil {
			return txErr
		}

		// Drives whether the fulfillment filter offers "Ready for pickup".
		//
		// A read failure drops the pill rather than the page. The singleton
		// config row is seeded by migration so this should not happen, but the
		// orders list is the busiest screen in the admin and losing all of it
		// over one decorative filter is a bad trade — buildDeliveryRun already
		// settled the same question the same way on the dashboard.
		cfg, cfgErr := d.CheckoutService.GetShippingConfig(ctx, tx)
		if cfgErr != nil && !errors.Is(cfgErr, pgx.ErrNoRows) {
			return cfgErr
		}
		pickupEnabled = cfgErr == nil && cfg != nil && cfg.LocalPickupEnabled

		// Enrich each order with customer display info. Bounded by perPage,
		// so per-row lookup is acceptable here.
		rows = make([]admin.OrderRow, 0, len(orders))
		orderIDs := make([]uuid.UUID, 0, len(orders))
		for _, o := range orders {
			row := admin.OrderRow{
				Order:        o,
				CustomerName: "Guest",
				AccountType:  domain.AccountTypeRetail,
			}
			if o.CustomerID != nil {
				c, cErr := d.CustomerService.GetCustomer(ctx, tx, *o.CustomerID)
				if cErr != nil && !errors.Is(cErr, app.ErrCustomerNotFound) {
					return cErr
				}
				if c != nil {
					row.CustomerName = customerDisplayName(c)
					row.CustomerEmail = c.Email
					row.AccountType = c.AccountType
				}
			}
			rows = append(rows, row)
			orderIDs = append(orderIDs, o.ID)
		}

		// Single batched query for label-attempt failures across the page.
		failedLabelIDs, txErr = d.FulfillmentService.ListOrdersWithFailedLabelAttempts(ctx, tx, orderIDs)
		if txErr != nil {
			return txErr
		}
		for i := range rows {
			if failedLabelIDs[rows[i].Order.ID] {
				rows[i].LabelFailed = true
			}
		}

		// Colors retail rows by type. Wholesale has no subscriptions to flag.
		if channel == domain.OrderChannelRetail {
			subscriptionOrders, subErr := d.SubscriptionService.SubscriptionOrderFlags(ctx, tx, orders)
			if subErr != nil {
				return subErr
			}
			for i := range rows {
				rows[i].Subscription = subscriptionOrders[rows[i].Order.ID]
			}
		}

		// Only reach for fuzzy matches when an actual search term found nothing.
		// Suggestions are customers, not orders: the common miss is a
		// half-remembered name, and every customer links back to their orders.
		if len(rows) == 0 && search != "" {
			suggested, sErr := d.CustomerService.SuggestCustomers(ctx, tx, search, 5)
			if sErr != nil {
				return sErr
			}
			suggestions = suggested
		}
		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	hasMore := len(rows) > perPage
	if hasMore {
		rows = rows[:perPage]
	}

	name, role := staffNameRole(r)
	props := admin.OrderListProps{
		BasePath: basePath,
		Title:    title,
		Subtitle: subtitle,
		Rows:     rows,
		View:     view,
		Counts: admin.OrderViewCounts{
			NeedsAction: counts.NeedsAction,
			OnHold:      counts.OnHold,
			Shipped:     counts.Shipped,
			Archive:     counts.Archive,
			All:         counts.All,
		},
		Search:        search,
		Suggestions:   suggestions,
		Sort:          string(sort),
		Payment:       payment,
		Fulfillment:   fulfillment,
		PickupEnabled: pickupEnabled,
		Range:         dateRange,
		From:          minRawDate(q.Get("from"), dateRange),
		To:            minRawDate(q.Get("to"), dateRange),
		Min:           minRaw,
		Max:           maxRaw,
		TotalCount:    totalCount,
		Page:          page,
		PerPage:       perPage,
		HasMore:       hasMore,
		MerchantTZ:    d.MerchantTZ,
		Now:           time.Now(),
		StaffName:     name,
		StaffRole:     role,
	}

	if IsHTMX(r) {
		admin.OrderListContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	admin.OrderList(props).Render(ctx, w) //nolint:errcheck
}

// normalizeOrderSort clamps ?sort= to the closed sort enum. Anything else
// falls back to newest-placed-first rather than erroring.
func normalizeOrderSort(v string) store.OrderSort {
	switch store.OrderSort(v) {
	case store.OrderSortPlacedAsc,
		store.OrderSortTotalAsc,
		store.OrderSortTotalDesc,
		store.OrderSortNumberAsc,
		store.OrderSortNumberDesc:
		return store.OrderSort(v)
	default:
		return store.OrderSortPlacedDesc
	}
}

// normalizeOrderPayment clamps ?payment= to the payment status values.
func normalizeOrderPayment(v string) string {
	switch v {
	case "awaiting", "captured", "refunded", "partially_refunded", "failed", "pending_invoice":
		return v
	default:
		return ""
	}
}

// normalizeOrderFulfillment clamps ?fulfillment= to the fulfillment status values.
func normalizeOrderFulfillment(v string) string {
	switch v {
	case "unfulfilled", "partially_fulfilled", "fulfilled", "ready_for_pickup", "delivered":
		return v
	default:
		return ""
	}
}

// applyOrderStatusFilters layers the payment and fulfillment pickers onto the
// filter. They're independent of the view tabs, which constrain `status` — a
// staffer can be in "Open" and still narrow to unfulfilled-and-captured.
func applyOrderStatusFilters(payment, fulfillment string, f *store.OrderFilter) {
	if payment != "" {
		f.PaymentStatuses = []domain.PaymentStatus{domain.PaymentStatus(payment)}
	}
	if fulfillment != "" {
		fs := domain.FulfillmentStatus(fulfillment)
		f.FulfillmentStatus = &fs
	}
}

// normalizeOrderView returns the canonical view key for the orders list,
// defaulting to "needs_action" when unrecognized or empty.
func normalizeOrderView(v string) string {
	switch v {
	case "needs_action", "on_hold", "shipped", "archive", "all":
		return v
	default:
		return "needs_action"
	}
}

// applyOrderViewFilter mutates the filter to match the chosen view's bucket.
// "all" applies no status restriction.
func applyOrderViewFilter(view string, f *store.OrderFilter) {
	switch view {
	case "needs_action":
		f.Statuses = []domain.OrderStatus{domain.OrderStatusConfirmed, domain.OrderStatusProcessing}
		f.ExcludeUnconfirmed = true
	case "on_hold":
		s := domain.OrderStatusOnHold
		f.Status = &s
	case "shipped":
		s := domain.OrderStatusComplete
		f.Status = &s
	case "archive":
		f.Statuses = []domain.OrderStatus{domain.OrderStatusCancelled, domain.OrderStatusRefunded}
	}
}

// variantLabelCached resolves a variant's option label ("Whole Bean / 12oz"),
// caching each product's option-value names in labelCache so a multi-line order
// doesn't re-query options per item. Shared by the order detail screen and the
// packing-slip / invoice documents so they all identify the exact variant, not
// just the product.
func (d *Deps) variantLabelCached(ctx context.Context, tx pgx.Tx, productID, variantID uuid.UUID, labelCache map[uuid.UUID]map[uuid.UUID]string) (string, error) {
	labels, ok := labelCache[productID]
	if !ok {
		labels = map[uuid.UUID]string{}
		opts, err := d.CatalogService.ListProductOptions(ctx, tx, productID)
		if err != nil {
			return "", err
		}
		for _, opt := range opts {
			vals, err := d.CatalogService.ListProductOptionValues(ctx, tx, opt.ID)
			if err != nil {
				return "", err
			}
			for _, val := range vals {
				labels[val.ID] = val.Value
			}
		}
		labelCache[productID] = labels
	}
	return buildVariantLabel(ctx, tx, d, variantID, labels)
}

// buildVariantLabel joins the variant's option values (e.g., "Whole Bean / 12oz")
// using a per-product label map built from product options.
func buildVariantLabel(ctx context.Context, tx pgx.Tx, d *Deps, variantID uuid.UUID, labels map[uuid.UUID]string) (string, error) {
	vovs, err := d.CatalogService.ListVariantOptionValues(ctx, tx, variantID)
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(vovs))
	for _, vov := range vovs {
		if s, ok := labels[vov.ProductOptionValueID]; ok && s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " / "), nil
}

// canEditOrderLineItemsView mirrors the service-level guard so the swap UI
// only renders when the service would actually accept the change.
func canEditOrderLineItemsView(o *domain.Order) bool {
	if o.Status == domain.OrderStatusCancelled || o.Status == domain.OrderStatusRefunded {
		return false
	}
	switch o.FulfillmentStatus {
	case domain.FulfillmentStatusFulfilled,
		domain.FulfillmentStatusShipped,
		domain.FulfillmentStatusDelivered:
		return false
	}
	return true
}

// orderSubscriptionIDs is every subscription an order started or renewed: the
// one stamped on orders.subscription_id first, then any linked through
// subscription_orders, without repeats. An order covering several leaves the
// stamp null and has only the links; an older or imported order may have the
// stamp and no link row.
func (d *Deps) orderSubscriptionIDs(ctx context.Context, tx pgx.Tx, order *domain.Order) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	if order.SubscriptionID != nil {
		ids = append(ids, *order.SubscriptionID)
	}
	linked, err := d.SubscriptionService.ListSubscriptionsByOrder(ctx, tx, order.ID)
	if err != nil {
		return nil, fmt.Errorf("list order subscriptions: %w", err)
	}
	for _, sub := range linked {
		if !slices.Contains(ids, sub.ID) {
			ids = append(ids, sub.ID)
		}
	}
	return ids, nil
}

func (d *Deps) handleAdminOrderShow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var order *domain.Order
	var lineItems []domain.LineItem
	var adjustments []domain.Adjustment
	var customer *domain.Customer
	var shippingAddress *domain.Address
	var shipments []domain.Shipment
	var latestLabelAttempt *domain.LabelAttempt
	var enrichedItems []admin.EnrichedLineItem
	var accountPastDue bool
	var billingAddress *domain.Address
	var customerOrderCount int
	var couponCode string
	var activity []domain.AuditEntry
	var localDeliveryEnabled, localPickupEnabled, shipToIsLocal bool
	var canReviseLines bool
	var reviseBlocker string
	var subscriptionIDs []uuid.UUID
	var dealersChoice []admin.DealersChoiceLine
	var dealersChoicePrevious *domain.PreviousPicks
	var addressLock string
	var addressSubscriptions int

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		order, txErr = d.OrderService.GetOrderAsStaff(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		lineItems, txErr = d.OrderService.ListLineItems(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		adjustments, txErr = d.OrderService.ListAdjustments(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		shipments, txErr = d.FulfillmentService.ListShipmentsByOrder(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		latestLabelAttempt, txErr = d.FulfillmentService.GetLatestLabelAttempt(ctx, tx, id)
		if txErr != nil {
			return txErr
		}

		subscriptionIDs, txErr = d.orderSubscriptionIDs(ctx, tx, order)
		if txErr != nil {
			return txErr
		}

		// Flag a not-current account (invoices past terms) so the page can warn
		// staff before they fulfill more of this customer's orders.
		if order.CustomerID != nil {
			pastDue, pdErr := d.OrderService.PastDueCustomerFlags(ctx, tx, []uuid.UUID{*order.CustomerID})
			if pdErr != nil {
				return pdErr
			}
			accountPastDue = pastDue[*order.CustomerID]
		}

		// Resolve customer.
		if order.CustomerID != nil {
			customer, txErr = d.CustomerService.GetCustomer(ctx, tx, *order.CustomerID)
			if txErr != nil && !errors.Is(txErr, app.ErrCustomerNotFound) {
				return txErr
			}
		}

		// Resolve shipping address.
		shippingAddress, txErr = d.CustomerService.GetAddressByIDAsStaff(ctx, tx, order.ShippingAddressID)
		if txErr != nil && !errors.Is(txErr, app.ErrAddressNotFound) {
			return txErr
		}

		// Shipping config, for the convert-to-local controls: which local
		// channels the shop runs, and whether this address is inside the zone.
		//
		// A missing singleton row costs the controls, not the page — the same
		// trade the orders list makes for its pickup filter. Any other failure
		// propagates: hiding the controls on a real DB error would look exactly
		// like a shop with both local channels switched off, and staff would
		// have no way to tell those apart.
		cfg, cfgErr := d.CheckoutService.GetShippingConfig(ctx, tx)
		if cfgErr != nil && !errors.Is(cfgErr, pgx.ErrNoRows) {
			return cfgErr
		}
		if cfgErr == nil && cfg != nil {
			localDeliveryEnabled = cfg.LocalDeliveryEnabled
			localPickupEnabled = cfg.LocalPickupEnabled
			if shippingAddress != nil {
				shipToIsLocal = cfg.IsLocal(shippingAddress.PostalCode)
			}
		}

		// Whether staff may correct the ship-to, and if not, why. On an open
		// order the reason the service names (label bought, on a route) is
		// shown in place of the form; anything else is a real failure.
		if editErr := d.OrderService.ShippingAddressEditable(ctx, tx, order); editErr != nil {
			code, msg := mapError(editErr)
			if code >= http.StatusInternalServerError {
				return editErr
			}
			addressLock = msg
		} else {
			addressSubscriptions, txErr = d.OrderService.LiveSubscriptionsAtShippingAddress(ctx, tx, order)
			if txErr != nil {
				return txErr
			}
		}

		// Billing address. Usually the same row as shipping; the rail renders it
		// separately only when it differs.
		if order.BillingAddressID != order.ShippingAddressID {
			billingAddress, txErr = d.CustomerService.GetAddressByIDAsStaff(ctx, tx, order.BillingAddressID)
			if txErr != nil && !errors.Is(txErr, app.ErrAddressNotFound) {
				return txErr
			}
		} else {
			billingAddress = shippingAddress
		}

		// Lifetime order count, so the rail can say "first order" vs "regular".
		if order.CustomerID != nil {
			customerOrderCount, txErr = d.OrderService.CountCustomerOrders(ctx, tx, *order.CustomerID)
			if txErr != nil {
				return txErr
			}
		}

		// Activity feed: the order's own audit entries merged with those recorded
		// against its shipments (label bought, carrier refund, shipped email).
		// Newest first — the merge below re-sorts because each query is only
		// ordered within its own resource.
		activity, txErr = d.AuditQueryService.ListByResource(ctx, tx, "order", id)
		if txErr != nil {
			return txErr
		}
		for _, sh := range shipments {
			shipEntries, aErr := d.AuditQueryService.ListByResource(ctx, tx, "shipment", sh.ID)
			if aErr != nil {
				return aErr
			}
			activity = append(activity, shipEntries...)
		}
		slices.SortStableFunc(activity, func(a, b domain.AuditEntry) int {
			return b.CreatedAt.Compare(a.CreatedAt)
		})

		// The coupon the customer actually typed. The adjustments table shows the
		// discount's name, which is not what support gets asked about.
		coupon, cErr := d.DiscountService.GetCouponCodeForOrder(ctx, tx, order)
		if cErr != nil {
			return cErr
		}
		if coupon != nil {
			couponCode = coupon.Code
		}

		// Resolve variant + product names + sibling variants for each line item.
		enrichedItems = make([]admin.EnrichedLineItem, len(lineItems))
		// Per-product cache so multi-line orders don't re-query options.
		optionLabelByProduct := map[uuid.UUID]map[uuid.UUID]string{}
		for i, li := range lineItems {
			enrichedItems[i] = admin.EnrichedLineItem{LineItem: li}

			variant, vErr := d.CatalogService.GetVariant(ctx, tx, li.VariantID)
			if vErr != nil {
				if errors.Is(vErr, app.ErrVariantNotFound) {
					continue
				}
				return vErr
			}
			enrichedItems[i].VariantSKU = variant.SKU

			product, pErr := d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
			if pErr != nil {
				if errors.Is(pErr, app.ErrProductNotFound) {
					continue
				}
				return pErr
			}
			enrichedItems[i].ProductTitle = product.Title
			enrichedItems[i].ProductSlug = product.Slug

			labels, ok := optionLabelByProduct[product.ID]
			if !ok {
				labels = map[uuid.UUID]string{}
				opts, oErr := d.CatalogService.ListProductOptions(ctx, tx, product.ID)
				if oErr != nil {
					return oErr
				}
				for _, opt := range opts {
					vals, vlErr := d.CatalogService.ListProductOptionValues(ctx, tx, opt.ID)
					if vlErr != nil {
						return vlErr
					}
					for _, val := range vals {
						labels[val.ID] = val.Value
					}
				}
				optionLabelByProduct[product.ID] = labels
			}

			currentLabel, lErr := buildVariantLabel(ctx, tx, d, variant.ID, labels)
			if lErr != nil {
				return lErr
			}
			enrichedItems[i].CurrentLabel = currentLabel

			// Sibling variants (same product, same base price as the current
			// variant). Comparing base-to-base — not against the line item's
			// UnitPrice — keeps subscription-discounted orders swappable, since
			// the discount math depends only on the base price.
			allVariants, avErr := d.CatalogService.ListVariants(ctx, tx, product.ID)
			if avErr != nil {
				return avErr
			}
			currentBase, cbErr := d.PricingService.GetBasePrice(ctx, tx, li.VariantID, order.CurrencyCode)
			if cbErr != nil && !errors.Is(cbErr, app.ErrPriceNotFound) {
				return cbErr
			}
			for _, sv := range allVariants {
				if sv.ID != li.VariantID {
					if currentBase == nil {
						continue
					}
					price, pErr := d.PricingService.GetBasePrice(ctx, tx, sv.ID, order.CurrencyCode)
					if pErr != nil {
						if errors.Is(pErr, app.ErrPriceNotFound) {
							continue
						}
						return pErr
					}
					if price.Amount != currentBase.Amount {
						continue
					}
				}
				label, lblErr := buildVariantLabel(ctx, tx, d, sv.ID, labels)
				if lblErr != nil {
					return lblErr
				}
				if label == "" {
					label = sv.SKU
				}
				enrichedItems[i].SiblingVariants = append(enrichedItems[i].SiblingVariants, admin.SiblingVariant{
					ID:    sv.ID,
					Label: label,
				})
			}
		}

		plans, txErr := d.DealersChoiceService.PlanOrderPicks(ctx, tx, order, lineItems)
		if txErr != nil {
			return txErr
		}
		dealersChoice = dealersChoiceLines(plans, enrichedItems)
		if len(plans) > 0 {
			dealersChoicePrevious = plans[0].Previous
		}

		canReviseLines, reviseBlocker, txErr = d.OrderRevisionService.CanRevise(ctx, tx, order)
		return txErr
	})
	if err != nil {
		if errors.Is(err, app.ErrOrderNotFound) {
			http.NotFound(w, r)
			return
		}
		Error(w, r, err)
		return
	}

	// pollCount drives the label auto-refresh: while a BuyLabel attempt is
	// queued, the order page re-fetches itself every ~2s and carries an
	// incremented ?poll= so the template can stop the loop after a ceiling.
	pollCount := 0
	if p := r.URL.Query().Get("poll"); p != "" {
		if n, perr := strconv.Atoi(p); perr == nil && n > 0 {
			pollCount = n
		}
	}

	name, role := staffNameRole(r)
	props := admin.OrderShowProps{
		Order:              order,
		LineItems:          enrichedItems,
		Adjustments:        adjustments,
		Customer:           customer,
		ShippingAddress:    shippingAddress,
		Shipments:          shipments,
		LatestLabelAttempt: latestLabelAttempt,
		Flash:              r.URL.Query().Get("flash"),
		MerchantTZ:         d.MerchantTZ,
		StaffName:          name,
		StaffRole:          role,
		CanEditLineItems:   canEditOrderLineItemsView(order),
		CanReviseLines:     canReviseLines,
		ReviseBlocker:      reviseBlocker,
		AccountPastDue:     accountPastDue,
		PollCount:          pollCount,
		BillingAddress:     billingAddress,
		CustomerOrderCount: customerOrderCount,
		CouponCode:         couponCode,

		LocalDeliveryEnabled: localDeliveryEnabled,
		LocalPickupEnabled:   localPickupEnabled,
		ShipToIsLocal:        shipToIsLocal,
		SubscriptionIDs:      subscriptionIDs,
		Subscription:         len(subscriptionIDs) > 0 || app.IsSubscriptionSignupOrder(order.Metadata),

		DealersChoice:         dealersChoice,
		DealersChoicePrevious: dealersChoicePrevious,

		AddressLock:          addressLock,
		AddressSubscriptions: addressSubscriptions,

		PaymentDueAt: orderPaymentDueAt(order, customer, d.MerchantTZ),
		Activity:     activity,
	}

	if IsHTMX(r) {
		admin.OrderShowContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	admin.OrderShow(props).Render(ctx, w) //nolint:errcheck
}

// orderPaymentDueAt is when a terms-billed order is due: placement plus the
// customer's NET terms. Card-paid retail orders settle at checkout and have no
// due date, so they get nil.
func orderPaymentDueAt(order *domain.Order, customer *domain.Customer, loc *time.Location) *time.Time {
	if order.Channel != domain.OrderChannelWholesale || customer == nil {
		return nil
	}
	switch order.PaymentStatus {
	case domain.PaymentStatusPendingInvoice, domain.PaymentStatusInvoiced,
		domain.PaymentStatusOverdue, domain.PaymentStatusPartiallyPaid:
		// app.InvoiceDueDate, not arithmetic of its own: this row sits beside
		// the QuickBooks invoice number, and staff read the two as one answer.
		// It used to AddDate on the UTC instant and re-zone for display, which
		// agreed with QB on ordinary orders and disagreed by a day whenever a
		// term spanned a DST change — AddDate keeps the UTC time-of-day, so
		// re-zoning it moves by the offset.
		due := app.InvoiceDueDate(order.PlacedAt, app.EffectivePaymentTermsDays(customer), loc)
		return &due
	default:
		return nil
	}
}

func (d *Deps) handleAdminOrderCancel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.CancelOrder(ctx, tx, id, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Order+cancelled", http.StatusSeeOther)
}

// handleAdminOrderMarkPaid is the manual fallback for capturing a wholesale
// invoice payment QuickBooks didn't reconcile. It flips the order to paid
// (captured); the optional send_email checkbox opts into the same customer
// payment-confirmation email the automatic QB capture sends. Eligibility is
// enforced in the service (QB-owned, unsettled invoice) — ineligible orders
// return ErrOrderNotPayable (422).
func (d *Deps) handleAdminOrderMarkPaid(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	sendEmail := r.PostFormValue("send_email") == "on"

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.MarkWholesaleOrderPaid(ctx, tx, id, sendEmail, "", staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	flash := "Order+marked+as+paid"
	if sendEmail {
		flash = "Order+marked+as+paid+%E2%80%94+confirmation+emailed"
	}
	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash="+flash, http.StatusSeeOther)
}

func (d *Deps) handleAdminOrderRefund(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	// The service checks the order is refundable before Stripe is called, calls
	// Stripe outside any transaction, then records the result. If the
	// charge.refunded webhook beat it to recording, that is still a success.
	if err := d.OrderService.IssueRefund(ctx, d.Pool, id, staffActor(r)); err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Order+refunded", http.StatusSeeOther)
}

func (d *Deps) handleAdminOrderFulfill(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.FulfillOrder(ctx, tx, id, app.RefuseUnpaid, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Order+fulfilled", http.StatusSeeOther)
}

func (d *Deps) handleAdminOrderLineItemVariantUpdate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	orderID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	lineItemID, err := uuid.Parse(r.PathValue("lineItemID"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if err := r.ParseForm(); err != nil {
		Error(w, r, err)
		return
	}
	newVariantID, err := uuid.Parse(r.FormValue("variant_id"))
	if err != nil {
		Error(w, r, app.ErrVariantNotFound)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.ChangeLineItemVariant(ctx, tx, orderID, lineItemID, newVariantID, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, "/admin/orders/"+orderID.String()+"?flash=Grind+updated", http.StatusSeeOther)
}

func (d *Deps) handleAdminOrderShip(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.ShipOrder(ctx, tx, id, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Order+marked+as+shipped", http.StatusSeeOther)
}

func (d *Deps) handleAdminOrderRevertFulfillment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.RevertFulfillment(ctx, tx, id, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Fulfillment+reverted", http.StatusSeeOther)
}

func (d *Deps) handleAdminOrderRevertShipment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.RevertShipment(ctx, tx, id, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Shipment+reverted", http.StatusSeeOther)
}

// handleAdminOrderReadyForPickup transitions a pickup order to ready and
// emails the customer. Only valid for orders where shipping_method == pickup.
func (d *Deps) handleAdminOrderReadyForPickup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.MarkReadyForPickup(ctx, tx, id, app.AllowUnpaid, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Customer+notified+pickup+is+ready", http.StatusSeeOther)
}

// handleAdminOrderPickedUp completes a pickup order after the customer
// collects it. No email — the customer is standing at the counter.
func (d *Deps) handleAdminOrderPickedUp(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.MarkPickedUp(ctx, tx, id, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Order+marked+as+picked+up", http.StatusSeeOther)
}

// handleAdminOrderOutForDelivery dispatches a local-delivery order on
// delivery day and emails the customer.
func (d *Deps) handleAdminOrderOutForDelivery(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.MarkOutForDelivery(ctx, tx, id, app.AllowUnpaid, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}
	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash=Out+for+local+delivery", http.StatusSeeOther)
}

// handleAdminOrderShippingMethod swaps a local-fulfillment order between
// pickup and local_delivery. Valid only before the order has shipped/been
// picked up; rejects other methods at the service layer.
func (d *Deps) handleAdminOrderShippingMethod(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	target := domain.ShippingMethod(r.FormValue("method"))

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		// "shipped" converts off the local channel (comped shipping, unlocks
		// the label flow); everything else is a pickup↔local_delivery swap.
		// The return trip has its own route — see handleAdminOrderConvertToLocal.
		if target == domain.ShippingMethodShipped {
			_, txErr = d.OrderService.ConvertLocalOrderToShipped(ctx, tx, id, staffActor(r))
		} else {
			_, txErr = d.OrderService.SwapLocalShippingMethod(ctx, tx, id, target, staffActor(r))
		}
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	var flash string
	switch target {
	case domain.ShippingMethodPickup:
		flash = "Shipping+method+changed+to+local+pickup"
	case domain.ShippingMethodLocalDelivery:
		flash = "Shipping+method+changed+to+local+delivery"
	case domain.ShippingMethodShipped:
		flash = "Converted+to+mail-out.+Get+shipping+rates+to+print+a+label."
	default:
		flash = "Shipping+method+updated"
	}
	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash="+flash, http.StatusSeeOther)
}

// handleAdminOrderConvertToLocal moves an order off the carrier channel and
// onto local delivery or pickup — the return leg of the mail-out conversion,
// for an order that was placed as a mail-out but belongs on the van.
//
// Its own route rather than another branch of handleAdminOrderShippingMethod:
// that handler picks its service call from the target method alone, and both
// directions share the same two local targets. Splitting on intent keeps the
// dispatch readable instead of making it read the order back to guess.
func (d *Deps) handleAdminOrderConvertToLocal(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	target := domain.ShippingMethod(r.FormValue("method"))

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.ConvertShippedOrderToLocal(ctx, tx, id, target, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	// Only the two local targets reach here — the service rejects anything
	// else — so there is no third case to write a message for.
	flash := "Converted+to+local+pickup.+Mark+it+ready+when+the+bag+is+on+the+shelf."
	if target == domain.ShippingMethodLocalDelivery {
		flash = "Converted+to+local+delivery.+It+is+on+the+delivery+queue+now."
	}
	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash="+flash, http.StatusSeeOther)
}

// handleAdminOrderShippingAddress corrects an order's ship-to from the edit
// form on the order page. The address is saved to the order customer's
// address book (reusing a row only if it matches exactly, see
// FindOrCreateExactAddress) and the order is pointed at it; with
// move_subscriptions ticked, their live subscriptions at the old address move
// too. Needs orders:fulfill (registerOrderRoutes): how the order reaches the
// customer is fulfillment's to change.
//
// A refusal a person can act on (bad ZIP, label bought, on a route) comes back
// as a flash on the order page rather than an error page, so the form is one
// click away.
func (d *Deps) handleAdminOrderShippingAddress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	optional := func(name string) *string {
		v := strings.TrimSpace(r.FormValue(name))
		if v == "" {
			return nil
		}
		return &v
	}
	params := store.CreateAddressParams{
		FirstName:   strings.TrimSpace(r.FormValue("first_name")),
		LastName:    strings.TrimSpace(r.FormValue("last_name")),
		Company:     optional("company"),
		Line1:       strings.TrimSpace(r.FormValue("line1")),
		Line2:       optional("line2"),
		City:        strings.TrimSpace(r.FormValue("city")),
		State:       strings.TrimSpace(r.FormValue("state")),
		PostalCode:  strings.TrimSpace(r.FormValue("postal_code")),
		CountryCode: "US",
	}
	moveSubs := r.FormValue("move_subscriptions") != ""
	back := "/admin/orders/" + id.String()

	if params.FirstName == "" || params.LastName == "" || params.Line1 == "" ||
		params.City == "" || params.State == "" || params.PostalCode == "" {
		http.Redirect(w, r, back+"?flash="+url.QueryEscape("Address not saved: name, street, city, state and ZIP are all required."), http.StatusSeeOther)
		return
	}

	var change *app.ShippingAddressChange
	var unchanged bool
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		order, txErr := d.OrderService.GetOrderAsStaff(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		if order.CustomerID == nil {
			return app.ErrOrderAddressLocked
		}
		addr, txErr := d.CustomerService.FindOrCreateExactAddress(ctx, tx, *order.CustomerID, params, staffActor(r))
		if txErr != nil {
			return txErr
		}
		if addr.ID == order.ShippingAddressID {
			unchanged = true
			return nil
		}
		change, txErr = d.OrderService.ChangeShippingAddress(ctx, tx, id, addr.ID, moveSubs, staffActor(r))
		return txErr
	})
	if err != nil {
		code, msg := mapError(err)
		if code >= http.StatusInternalServerError || errors.Is(err, app.ErrOrderNotFound) {
			Error(w, r, err)
			return
		}
		http.Redirect(w, r, back+"?flash="+url.QueryEscape("Address not saved: "+msg), http.StatusSeeOther)
		return
	}

	if unchanged {
		http.Redirect(w, r, back+"?flash="+url.QueryEscape("Nothing to save: that is already the ship-to address."), http.StatusSeeOther)
		return
	}
	flash := "Ship-to address updated. Shipping and tax were not recalculated."
	switch n := len(change.MovedSubscriptions); n {
	case 0:
	case 1:
		flash += " Their subscription now ships there too."
	default:
		flash += fmt.Sprintf(" Their %d subscriptions now ship there too.", n)
	}
	http.Redirect(w, r, back+"?flash="+url.QueryEscape(flash), http.StatusSeeOther)
}

// handleAdminOrderInternalNote saves the staff-only note on an order. Blank
// input clears it. Needs only orders:view (registerOrderRoutes): every staff
// role that can open the order can annotate it.
func (d *Deps) handleAdminOrderInternalNote(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	note := r.FormValue("internal_note")

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.SetOrderInternalNote(ctx, tx, id, note, staffActor(r))
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	flash := "Internal+note+saved"
	if strings.TrimSpace(note) == "" {
		flash = "Internal+note+cleared"
	}
	http.Redirect(w, r, "/admin/orders/"+id.String()+"?flash="+flash, http.StatusSeeOther)
}

func (d *Deps) handleAdminOrderPackingSlip(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var props admin.PackingSlipProps
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		props, txErr = d.loadPackingSlipProps(ctx, tx, id)
		return txErr
	})
	if err != nil {
		if errors.Is(err, app.ErrOrderNotFound) {
			http.NotFound(w, r)
			return
		}
		Error(w, r, err)
		return
	}

	admin.PackingSlip(props).Render(ctx, w) //nolint:errcheck
}

// loadPackingSlipProps fetches everything needed to render a single packing
// slip (order, line items + product/variant enrichment, customer, shipping
// address). Pure read; safe to call multiple times in one tx for the batch
// renderer.
func (d *Deps) loadPackingSlipProps(ctx context.Context, tx pgx.Tx, id uuid.UUID) (admin.PackingSlipProps, error) {
	order, err := d.OrderService.GetOrderAsStaff(ctx, tx, id)
	if err != nil {
		return admin.PackingSlipProps{}, err
	}
	lineItems, err := d.OrderService.ListLineItems(ctx, tx, id)
	if err != nil {
		return admin.PackingSlipProps{}, err
	}

	var customer *domain.Customer
	if order.CustomerID != nil {
		customer, err = d.CustomerService.GetCustomer(ctx, tx, *order.CustomerID)
		if err != nil && !errors.Is(err, app.ErrCustomerNotFound) {
			return admin.PackingSlipProps{}, err
		}
	}

	shippingAddress, err := d.CustomerService.GetAddressByIDAsStaff(ctx, tx, order.ShippingAddressID)
	if err != nil && !errors.Is(err, app.ErrAddressNotFound) {
		return admin.PackingSlipProps{}, err
	}

	enrichedItems := make([]admin.EnrichedLineItem, len(lineItems))
	optionLabelByProduct := map[uuid.UUID]map[uuid.UUID]string{}
	for i, li := range lineItems {
		enrichedItems[i] = admin.EnrichedLineItem{LineItem: li}

		variant, vErr := d.CatalogService.GetVariant(ctx, tx, li.VariantID)
		if vErr != nil {
			if errors.Is(vErr, app.ErrVariantNotFound) {
				continue
			}
			return admin.PackingSlipProps{}, vErr
		}
		enrichedItems[i].VariantSKU = variant.SKU

		product, pErr := d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
		if pErr != nil {
			if errors.Is(pErr, app.ErrProductNotFound) {
				continue
			}
			return admin.PackingSlipProps{}, pErr
		}
		enrichedItems[i].ProductTitle = product.Title

		label, lErr := d.variantLabelCached(ctx, tx, product.ID, variant.ID, optionLabelByProduct)
		if lErr != nil {
			return admin.PackingSlipProps{}, lErr
		}
		enrichedItems[i].CurrentLabel = label
	}

	plans, err := d.DealersChoiceService.PlanOrderPicks(ctx, tx, order, lineItems)
	if err != nil {
		return admin.PackingSlipProps{}, err
	}
	applyPackingSlipPicks(plans, enrichedItems)

	return admin.PackingSlipProps{
		Order:           order,
		LineItems:       enrichedItems,
		Customer:        customer,
		ShippingAddress: shippingAddress,
		MerchantTZ:      d.MerchantTZ,
	}, nil
}

func (d *Deps) handleAdminOrderInvoice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	var props admin.OrderInvoiceProps
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		props, txErr = d.loadOrderInvoiceProps(ctx, tx, id)
		return txErr
	})
	if err != nil {
		if errors.Is(err, app.ErrOrderNotFound) {
			http.NotFound(w, r)
			return
		}
		Error(w, r, err)
		return
	}

	admin.OrderInvoice(props).Render(ctx, w) //nolint:errcheck
}

// handleAdminOrderInvoiceBatch renders one print-ready HTML document containing
// invoices for every ID in the comma-separated `ids` query param. Used by the
// "print invoices" bulk action on the orders list — opens in a new tab and
// auto-fires window.print() on load.
func (d *Deps) handleAdminOrderInvoiceBatch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	raw := strings.TrimSpace(r.URL.Query().Get("ids"))
	if raw == "" {
		http.Error(w, "no orders selected", http.StatusBadRequest)
		return
	}

	parts := strings.Split(raw, ",")
	const maxBatch = 100
	if len(parts) > maxBatch {
		http.Error(w, fmt.Sprintf("too many orders (max %d per batch)", maxBatch), http.StatusBadRequest)
		return
	}

	ids := make([]uuid.UUID, 0, len(parts))
	seen := make(map[uuid.UUID]struct{}, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		id, err := uuid.Parse(p)
		if err != nil {
			http.Error(w, "invalid order id: "+p, http.StatusBadRequest)
			return
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		http.Error(w, "no orders selected", http.StatusBadRequest)
		return
	}

	items := make([]admin.OrderInvoiceProps, 0, len(ids))
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		for _, id := range ids {
			props, txErr := d.loadOrderInvoiceProps(ctx, tx, id)
			if txErr != nil {
				return txErr
			}
			items = append(items, props)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, app.ErrOrderNotFound) {
			http.NotFound(w, r)
			return
		}
		Error(w, r, err)
		return
	}

	admin.OrderInvoiceBatch(admin.OrderInvoiceBatchProps{Items: items}).Render(ctx, w) //nolint:errcheck
}

// maxBatchOrderIDs caps the bulk-fulfillment forms at the same size as the
// invoice batch — 100 orders per action.
const maxBatchOrderIDs = 100

// maxFailuresInRedirect bounds the per-order failure list carried back in the
// /admin/fulfillment redirect URL. Above this count, the rest are summarised
// behind fail_truncated=1 so the URL stays well under typical 8KB limits.
const maxFailuresInRedirect = 25

// parseBatchOrderIDs parses a comma-separated list of order UUIDs from a bulk
// action form field. Trims whitespace, dedupes, enforces maxBatchOrderIDs.
// Returns (ids, 0, "") on success, or (nil, status, message) on failure that
// the caller should write back as an HTTP error response.
func parseBatchOrderIDs(raw string) ([]uuid.UUID, int, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, http.StatusBadRequest, "no orders selected"
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxBatchOrderIDs {
		return nil, http.StatusBadRequest, fmt.Sprintf("too many orders (max %d per batch)", maxBatchOrderIDs)
	}
	ids := make([]uuid.UUID, 0, len(parts))
	seen := make(map[uuid.UUID]struct{}, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		id, err := uuid.Parse(p)
		if err != nil {
			return nil, http.StatusBadRequest, "invalid order id: " + p
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, http.StatusBadRequest, "no orders selected"
	}
	return ids, 0, ""
}

// fulfillmentReturnPath resolves the queue a batch action should redirect back
// to from its return_to form field, so an action started on the wholesale queue
// lands back there instead of the retail queue. Validated against the known
// queue paths (defaulting to retail) so a forged return_to can't bounce staff
// off to an arbitrary URL.
func fulfillmentReturnPath(r *http.Request) string {
	if r.PostFormValue("return_to") == "/admin/wholesale/fulfillment" {
		return "/admin/wholesale/fulfillment"
	}
	return "/admin/fulfillment"
}

// fulfillmentReturnView is the tab a batch action was started from: Ready to
// ship when it says so, otherwise the default. Only those two have bulk verbs.
func fulfillmentReturnView(r *http.Request) string {
	if r.PostFormValue("return_view") == "ready_to_ship" {
		return "ready_to_ship"
	}
	return ""
}

// buildBatchResultRedirect constructs the fulfillment-queue redirect URL
// carrying the result of a just-completed bulk verb. basePath and view are the
// queue and tab the action was launched from (see fulfillmentReturnPath).
// Reasons are repeated params, one per failed order, because the text may
// contain commas.
func buildBatchResultRedirect(basePath, view, verb string, outcome app.BatchOutcome, selected []uuid.UUID) string {
	v := url.Values{}
	if view != "" {
		v.Set("view", view)
	}
	if len(selected) > 0 {
		parts := make([]string, len(selected))
		for i, id := range selected {
			parts[i] = id.String()
		}
		v.Set("selected", strings.Join(parts, ","))
	}
	v.Set("batch_result", verb)
	v.Set("ok", strconv.Itoa(len(outcome.Succeeded)))
	v.Set("fail", strconv.Itoa(len(outcome.Failed)))
	if len(outcome.Failed) > 0 {
		n := len(outcome.Failed)
		truncated := false
		if n > maxFailuresInRedirect {
			n = maxFailuresInRedirect
			truncated = true
		}
		ids := make([]string, n)
		reasons := make([]string, n)
		for i := 0; i < n; i++ {
			ids[i] = outcome.Failed[i].OrderID.String()
			reasons[i] = outcome.Failed[i].Reason
		}
		v.Set("fail_ids", strings.Join(ids, ","))
		v["fail_reasons"] = reasons
		if truncated {
			v.Set("fail_truncated", "1")
		}
	}
	return basePath + "?" + v.Encode()
}

// handleAdminOrderPackingSlipBatch renders N packing slips in one print-ready
// document. GET /admin/orders/batch/packing-slips?ids=uuid1,uuid2,... Mirrors
// handleAdminOrderInvoiceBatch exactly — opens in a new tab from the
// fulfillment bulk action bar and fires window.print() on load.
func (d *Deps) handleAdminOrderPackingSlipBatch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	ids, status, msg := parseBatchOrderIDs(r.URL.Query().Get("ids"))
	if status != 0 {
		http.Error(w, msg, status)
		return
	}

	items := make([]admin.PackingSlipProps, 0, len(ids))
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		for _, id := range ids {
			props, txErr := d.loadPackingSlipProps(ctx, tx, id)
			if txErr != nil {
				return txErr
			}
			items = append(items, props)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, app.ErrOrderNotFound) {
			http.NotFound(w, r)
			return
		}
		Error(w, r, err)
		return
	}

	admin.PackingSlipBatch(admin.PackingSlipBatchProps{Items: items}).Render(ctx, w) //nolint:errcheck
}

// orderBatchVerb is one of OrderService's bulk methods.
type orderBatchVerb func(context.Context, *pgxpool.Pool, []uuid.UUID, app.Actor) (app.BatchOutcome, error)

// runOrderBatch applies a bulk verb to the posted order_ids, then redirects to
// the queue it was started from. The redirect carries the result for the
// banner, including per-order failure reasons, and the selection, so the rows
// still on the queue stay ticked for the next step.
func (d *Deps) runOrderBatch(w http.ResponseWriter, r *http.Request, verb string, run orderBatchVerb) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ids, status, msg := parseBatchOrderIDs(r.PostFormValue("order_ids"))
	if status != 0 {
		http.Error(w, msg, status)
		return
	}
	// selected is everything ticked; order_ids may be only the part of it this
	// verb applies to. It is display state, so a bad value falls back to
	// order_ids rather than refusing the action.
	selected, status, _ := parseBatchOrderIDs(r.PostFormValue("selected"))
	if status != 0 {
		selected = ids
	}
	outcome, err := run(r.Context(), d.Pool, ids, staffActor(r))
	if err != nil {
		Error(w, r, err)
		return
	}
	http.Redirect(w, r, buildBatchResultRedirect(fulfillmentReturnPath(r), fulfillmentReturnView(r), verb, outcome, selected), http.StatusSeeOther)
}

// handleAdminOrderFulfillBatch marks each selected order fulfilled.
// POST /admin/orders/batch/fulfill.
func (d *Deps) handleAdminOrderFulfillBatch(w http.ResponseWriter, r *http.Request) {
	d.runOrderBatch(w, r, "fulfilled", d.OrderService.FulfillBatch)
}

// handleAdminOrderShipBatch marks each selected order shipped, emailing the
// customers whose order has a tracked label. POST /admin/orders/batch/ship.
func (d *Deps) handleAdminOrderShipBatch(w http.ResponseWriter, r *http.Request) {
	d.runOrderBatch(w, r, "shipped", d.OrderService.ShipBatch)
}

// handleAdminOrderReadyForPickupBatch marks each selected order ready and
// emails the customer. POST /admin/orders/batch/ready-for-pickup.
func (d *Deps) handleAdminOrderReadyForPickupBatch(w http.ResponseWriter, r *http.Request) {
	d.runOrderBatch(w, r, "ready-for-pickup", d.OrderService.MarkReadyForPickupBatch)
}

// handleAdminOrderPickedUpBatch marks each selected order picked up.
// POST /admin/orders/batch/picked-up.
func (d *Deps) handleAdminOrderPickedUpBatch(w http.ResponseWriter, r *http.Request) {
	d.runOrderBatch(w, r, "picked-up", d.OrderService.MarkPickedUpBatch)
}

// handleAdminOrderOutForDeliveryBatch marks each selected order out for
// delivery and emails the customer. POST /admin/orders/batch/out-for-delivery.
func (d *Deps) handleAdminOrderOutForDeliveryBatch(w http.ResponseWriter, r *http.Request) {
	d.runOrderBatch(w, r, "out-for-delivery", d.OrderService.MarkOutForDeliveryBatch)
}

// loadOrderInvoiceProps fetches everything needed to render a single invoice
// (order, line items + product/variant enrichment, customer, both addresses).
// Pure read; safe to call multiple times in one tx for batch rendering.
func (d *Deps) loadOrderInvoiceProps(ctx context.Context, tx pgx.Tx, id uuid.UUID) (admin.OrderInvoiceProps, error) {
	order, err := d.OrderService.GetOrderAsStaff(ctx, tx, id)
	if err != nil {
		return admin.OrderInvoiceProps{}, err
	}
	lineItems, err := d.OrderService.ListLineItems(ctx, tx, id)
	if err != nil {
		return admin.OrderInvoiceProps{}, err
	}

	var customer *domain.Customer
	if order.CustomerID != nil {
		customer, err = d.CustomerService.GetCustomer(ctx, tx, *order.CustomerID)
		if err != nil && !errors.Is(err, app.ErrCustomerNotFound) {
			return admin.OrderInvoiceProps{}, err
		}
	}

	shippingAddress, err := d.CustomerService.GetAddressByIDAsStaff(ctx, tx, order.ShippingAddressID)
	if err != nil && !errors.Is(err, app.ErrAddressNotFound) {
		return admin.OrderInvoiceProps{}, err
	}

	var billingAddress *domain.Address
	if order.BillingAddressID == order.ShippingAddressID {
		billingAddress = shippingAddress
	} else {
		billingAddress, err = d.CustomerService.GetAddressByIDAsStaff(ctx, tx, order.BillingAddressID)
		if err != nil && !errors.Is(err, app.ErrAddressNotFound) {
			return admin.OrderInvoiceProps{}, err
		}
	}

	enrichedItems := make([]admin.EnrichedLineItem, len(lineItems))
	optionLabelByProduct := map[uuid.UUID]map[uuid.UUID]string{}
	for i, li := range lineItems {
		enrichedItems[i] = admin.EnrichedLineItem{LineItem: li}

		variant, vErr := d.CatalogService.GetVariant(ctx, tx, li.VariantID)
		if vErr != nil {
			if errors.Is(vErr, app.ErrVariantNotFound) {
				continue
			}
			return admin.OrderInvoiceProps{}, vErr
		}
		enrichedItems[i].VariantSKU = variant.SKU

		product, pErr := d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
		if pErr != nil {
			if errors.Is(pErr, app.ErrProductNotFound) {
				continue
			}
			return admin.OrderInvoiceProps{}, pErr
		}
		enrichedItems[i].ProductTitle = product.Title

		label, lErr := d.variantLabelCached(ctx, tx, product.ID, variant.ID, optionLabelByProduct)
		if lErr != nil {
			return admin.OrderInvoiceProps{}, lErr
		}
		enrichedItems[i].CurrentLabel = label
	}

	return admin.OrderInvoiceProps{
		Order:           order,
		LineItems:       enrichedItems,
		Customer:        customer,
		ShippingAddress: shippingAddress,
		BillingAddress:  billingAddress,
		MerchantTZ:      d.MerchantTZ,
	}, nil
}

// parseCents accepts a decimal string and returns the integer value. Empty
// string parses as 0 (so optional discount/shipping/tax fields default cleanly).
func parseCents(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, true
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// parseDollars accepts a dollar amount as typed by staff ("18", "18.5",
// "18.00", "$18.00", "1,800") and returns the value in integer cents. Empty
// string parses as 0 so optional money fields default cleanly. At most two
// fractional digits are allowed; anything else (letters, extra decimals, a bare
// "-") fails. Negative amounts are rejected — these are order totals, not
// adjustments.
func parseDollars(s string) (int, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "$")
	s = strings.ReplaceAll(s, ",", "")
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, true
	}

	whole, frac, hasDot := strings.Cut(s, ".")
	// A leading "." (".50") means no whole part; treat as zero dollars. A bare
	// "." with no fractional digits is not a number.
	if whole == "" && hasDot {
		if frac == "" {
			return 0, false
		}
		whole = "0"
	}
	if whole == "" {
		return 0, false
	}
	dollars, err := strconv.Atoi(whole)
	if err != nil || dollars < 0 {
		return 0, false
	}

	cents := 0
	if hasDot {
		switch len(frac) {
		case 0:
			// "18." — tolerate a trailing dot.
		case 1:
			d, err := strconv.Atoi(frac)
			if err != nil || d < 0 {
				return 0, false
			}
			cents = d * 10
		case 2:
			d, err := strconv.Atoi(frac)
			if err != nil || d < 0 {
				return 0, false
			}
			cents = d
		default:
			return 0, false
		}
	}
	return dollars*100 + cents, true
}
