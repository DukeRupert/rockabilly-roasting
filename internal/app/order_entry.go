package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/store"
)

// OrderEntryService takes an order a customer gave staff by phone, email or
// across the counter. It prices the order as checkout would, and staff may type
// over a line's price or, on the order, the shipping, discount and tax.
//
// Like OrderRevisionService, whose pricing it shares, it works in two steps:
// PlanEntry prices the order without writing, and CreateEntry prices it again
// and refuses unless the result matches what staff reviewed.
//
// It takes no card. An order is recorded as already paid, or as owed: a
// wholesale order on the account's terms, a retail one until staff mark it paid.
type OrderEntryService struct {
	rev        *OrderRevisionService
	customers  *CustomerService
	shipping   *store.ShippingStore
	merchantTZ *time.Location
}

// NewOrderEntryService creates an OrderEntryService. It emails through rev's
// enqueuer.
func NewOrderEntryService(rev *OrderRevisionService, customers *CustomerService, shipping *store.ShippingStore, merchantTZ *time.Location) *OrderEntryService {
	return &OrderEntryService{rev: rev, customers: customers, shipping: shipping, merchantTZ: merchantTZ}
}

// OrderEntryLine is one line of the order. UnitPrice is a price staff typed, in
// cents; nil prices the line from the catalog.
type OrderEntryLine struct {
	VariantID uuid.UUID
	Quantity  int
	UnitPrice *int
}

// OrderEntry is an order as staff typed it.
type OrderEntry struct {
	// Ref names this form, from NewOrderEntryRef. The order's number is made
	// from it, so saving one form twice cannot make two orders.
	Ref string

	// CustomerID is an existing customer. When nil, the three fields after it
	// make a new retail customer.
	CustomerID *uuid.UUID
	Email      string
	FirstName  string
	LastName   string

	Channel domain.OrderChannel
	Method  domain.ShippingMethod

	// Where it goes: one of the customer's saved addresses, the shop's own
	// address (for pickup), or else NewAddress.
	AddressID   *uuid.UUID
	ShopAddress bool
	NewAddress  store.CreateAddressParams

	Lines []OrderEntryLine

	// Typed over what checkout would charge, in cents. Nil calculates shipping
	// and tax, and means no discount.
	Shipping *int
	Discount *int
	Tax      *int

	// Paid records money already taken outside this form.
	// StripePaymentIntentID optionally says which Stripe payment it was.
	Paid                  bool
	StripePaymentIntentID string

	PONumber string
	Notes    string
	// Notify emails the customer the usual order confirmation.
	Notify bool
}

// OrderEntryPlan is a priced order, ready to show or to save.
type OrderEntryPlan struct {
	Lines    []RevisedLine
	Subtotal int
	Discount int
	Shipping int
	Tax      int
	Total    int
	// Warnings are things staff should know but may override.
	Warnings []string
	// Fingerprint identifies the priced order. CreateEntry refuses one that no
	// longer matches.
	Fingerprint string
}

// NewOrderEntryRef returns a reference for a fresh form.
func NewOrderEntryRef() string {
	b := make([]byte, 5)
	rand.Read(b) //nolint:errcheck // never fails since Go 1.24
	return strings.ToUpper(hex.EncodeToString(b))
}

// Number is the order number this entry will be saved under. It reads like
// every other order of its channel.
func (e OrderEntry) Number() string {
	if e.Channel == domain.OrderChannelWholesale {
		return "WO-" + e.Ref
	}
	return "ORD-" + e.Ref
}

func validOrderEntryRef(ref string) bool {
	b, err := hex.DecodeString(ref)
	return err == nil && len(b) == 5 && ref == strings.ToUpper(ref)
}

// EntryCatalog lists what the customer can order on a channel. Pass nil for a
// customer not yet on file.
func (s *OrderEntryService) EntryCatalog(ctx context.Context, tx pgx.Tx, customer *domain.Customer, channel domain.OrderChannel) ([]RevisionProduct, error) {
	if customer == nil {
		customer = &domain.Customer{}
	}
	return s.rev.orderableCatalog(ctx, tx, customer, channel)
}

// entryCustomer resolves who the order is for. A new customer comes back with
// no ID; nothing is written until CreateEntry.
func (s *OrderEntryService) entryCustomer(ctx context.Context, tx pgx.Tx, e OrderEntry) (*domain.Customer, error) {
	if e.CustomerID != nil {
		c, err := s.customers.GetCustomer(ctx, tx, *e.CustomerID)
		if err != nil {
			return nil, err
		}
		if e.Channel == domain.OrderChannelWholesale && !c.IsApprovedWholesale() {
			return nil, ErrOrderEntryNotWholesale
		}
		return c, nil
	}
	if e.Email == "" || e.FirstName == "" || e.LastName == "" {
		return nil, ErrOrderEntryCustomer
	}
	if e.Channel == domain.OrderChannelWholesale {
		return nil, ErrOrderEntryNotWholesale
	}
	switch _, err := s.customers.GetCustomerByEmail(ctx, tx, e.Email); {
	case err == nil:
		return nil, ErrOrderEntryCustomerExists
	case !errors.Is(err, ErrCustomerNotFound):
		return nil, err
	}
	return &domain.Customer{Email: domain.NormalizeEmail(e.Email), FirstName: e.FirstName, LastName: e.LastName}, nil
}

// entryAddress resolves where the order goes. Only a saved address has an ID.
func (s *OrderEntryService) entryAddress(ctx context.Context, tx pgx.Tx, e OrderEntry, customer *domain.Customer, cfg *domain.ShippingConfig) (*domain.Address, error) {
	if e.AddressID != nil {
		if customer.ID == uuid.Nil {
			return nil, ErrAddressNotFound
		}
		return s.customers.GetAddress(ctx, tx, *e.AddressID, customer.ID)
	}

	p := e.NewAddress
	if e.ShopAddress {
		if e.Method != domain.ShippingMethodPickup {
			return nil, ErrOrderEntryNoAddress
		}
		if cfg.OriginStreet1 == "" || cfg.OriginCity == "" || cfg.OriginState == "" || cfg.OriginZip == "" {
			return nil, ErrOrderEntryShopAddress
		}
		p = store.CreateAddressParams{
			FirstName:   customer.FirstName,
			LastName:    customer.LastName,
			Line1:       cfg.OriginStreet1,
			City:        cfg.OriginCity,
			State:       cfg.OriginState,
			PostalCode:  cfg.OriginZip,
			CountryCode: cfg.OriginCountry,
		}
		if cfg.OriginStreet2 != "" {
			p.Line2 = &cfg.OriginStreet2
		}
	}
	if p.CountryCode == "" {
		p.CountryCode = "US"
	}
	if p.FirstName == "" && p.LastName == "" {
		p.FirstName, p.LastName = customer.FirstName, customer.LastName
	}
	if p.Line1 == "" && p.City == "" && p.PostalCode == "" {
		return nil, ErrOrderEntryNoAddress
	}
	if p.Line1 == "" || p.City == "" || p.State == "" || p.PostalCode == "" {
		return nil, ErrAddressIncomplete
	}
	p = normalizeAddressParams(p)
	if err := validateAddressParams(p); err != nil {
		return nil, err
	}
	a := addressForKey(p)
	a.Company = p.Company
	return &a, nil
}

// entryResolved is an entry with everything it names looked up.
type entryResolved struct {
	customer *domain.Customer
	address  *domain.Address
	plan     *OrderEntryPlan
}

// PlanEntry prices an order without writing anything.
func (s *OrderEntryService) PlanEntry(ctx context.Context, tx pgx.Tx, e OrderEntry) (*OrderEntryPlan, error) {
	r, err := s.resolve(ctx, tx, e)
	if err != nil {
		return nil, err
	}
	return r.plan, nil
}

func (s *OrderEntryService) resolve(ctx context.Context, tx pgx.Tx, e OrderEntry) (*entryResolved, error) {
	if e.Channel != domain.OrderChannelRetail && e.Channel != domain.OrderChannelWholesale {
		return nil, fmt.Errorf("order entry: unknown channel %q", e.Channel)
	}
	wholesale := e.Channel == domain.OrderChannelWholesale
	if wholesale && e.Tax != nil {
		return nil, ErrOrderEntryTaxWholesale
	}
	if err := checkAmounts(maxOrderTotalCents, e.Shipping, e.Discount, e.Tax); err != nil {
		return nil, err
	}

	customer, err := s.entryCustomer(ctx, tx, e)
	if err != nil {
		return nil, err
	}
	cfg, err := s.shipping.GetConfig(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("get shipping config: %w", err)
	}
	address, err := s.entryAddress(ctx, tx, e, customer, cfg)
	if err != nil {
		return nil, err
	}
	switch e.Method {
	case domain.ShippingMethodShipped, domain.ShippingMethodPickup:
	case domain.ShippingMethodLocalDelivery:
		if !cfg.LocalDeliveryEnabled || !cfg.IsLocal(address.PostalCode) {
			return nil, ErrFulfillmentUnavailable
		}
	default:
		return nil, ErrFulfillmentUnavailable
	}

	rc := &revisionContext{
		customer: customer,
		variants: map[uuid.UUID]*domain.Variant{},
		products: map[uuid.UUID]*domain.Product{},
	}
	plan := &OrderEntryPlan{}
	if plan.Lines, err = s.priceLines(ctx, tx, rc, e); err != nil {
		return nil, err
	}
	for _, l := range plan.Lines {
		plan.Subtotal += l.Total
	}

	plan.Discount = valueOr(e.Discount, 0)
	if e.Shipping != nil {
		plan.Shipping = *e.Shipping
	} else if !wholesale {
		// Wholesale shipping is agreed with the account, never calculated.
		plan.Shipping = cfg.CalculateForMethod(plan.Subtotal-plan.Discount, address.PostalCode, &e.Method)
	}
	if e.Tax != nil {
		plan.Tax = *e.Tax
	} else if plan.Tax, err = s.rev.tax(ctx, tx, rc, plan.Lines, customer.TaxExempt, address.State); err != nil {
		return nil, err
	}
	if plan.Total, err = orderTotal(e.Channel, plan.Subtotal, plan.Discount, plan.Shipping, plan.Tax); err != nil {
		return nil, err
	}
	if wholesale {
		plan.Warnings = s.rev.moqWarnings(rc, plan.Lines)
	}
	plan.Fingerprint = orderEntryFingerprint(e, address, plan)
	return &entryResolved{customer: customer, address: address, plan: plan}, nil
}

func (s *OrderEntryService) priceLines(ctx context.Context, tx pgx.Tx, rc *revisionContext, e OrderEntry) ([]RevisedLine, error) {
	if len(e.Lines) == 0 {
		return nil, ErrCartEmpty
	}
	catalog, err := s.rev.orderableCatalog(ctx, tx, rc.customer, e.Channel)
	if err != nil {
		return nil, err
	}
	orderable := map[uuid.UUID]bool{}
	for _, p := range catalog {
		for _, v := range p.Variants {
			orderable[v.ID] = true
		}
	}

	seen := map[uuid.UUID]bool{}
	lines := make([]RevisedLine, 0, len(e.Lines))
	for _, l := range e.Lines {
		if l.Quantity < 1 || l.Quantity > 999 {
			return nil, ErrOrderRevisionQuantity
		}
		if err := checkAmounts(maxUnitPriceCents, l.UnitPrice); err != nil {
			return nil, err
		}
		if !orderable[l.VariantID] {
			return nil, ErrOrderRevisionVariant
		}
		if seen[l.VariantID] {
			return nil, ErrOrderRevisionDuplicate
		}
		seen[l.VariantID] = true

		unit, err := s.rev.lineUnitPrice(ctx, tx, e.Channel, l.VariantID, rc.customer.ID, l.Quantity, l.UnitPrice)
		if err != nil {
			return nil, err
		}
		label, err := s.rev.variantLabel(ctx, tx, rc, l.VariantID)
		if err != nil {
			return nil, err
		}
		v, err := s.rev.variant(ctx, tx, rc, l.VariantID)
		if err != nil {
			return nil, err
		}
		lines = append(lines, RevisedLine{
			ProductID: v.ProductID,
			VariantID: l.VariantID,
			Label:     label,
			SKU:       v.SKU,
			Quantity:  l.Quantity,
			UnitPrice: unit,
			Total:     unit * l.Quantity,
			Change:    LineAdded,
		})
	}
	return lines, nil
}

// orderEntryFingerprint hashes who the order is for, where and how it goes,
// what it costs and whether it is paid, so a save can prove it is saving what
// staff reviewed. Notes, the PO number and the email choice are left out:
// changing those needs no second look.
func orderEntryFingerprint(e OrderEntry, a *domain.Address, plan *OrderEntryPlan) string {
	h := sha256.New()
	customer := domain.NormalizeEmail(e.Email)
	if e.CustomerID != nil {
		customer = e.CustomerID.String()
	}
	fmt.Fprintf(h, "entry:%q:%q:%q:%q:%t:%q\n", e.Ref, customer, e.Channel, e.Method, e.Paid, e.StripePaymentIntentID)
	fmt.Fprintf(h, "to:%s:%t:%q\n", a.ID, e.ShopAddress, domain.AddressKey(*a))
	for _, l := range plan.Lines {
		fmt.Fprintf(h, "line:%s:%d:%d\n", l.VariantID, l.Quantity, l.UnitPrice)
	}
	fmt.Fprintf(h, "tot:%d:%d:%d:%d:%d\n", plan.Subtotal, plan.Discount, plan.Shipping, plan.Tax, plan.Total)
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// CreateEntry saves an order staff reviewed. It prices the order again and
// refuses with ErrOrderEntryStale unless the result matches
// reviewedFingerprint, and with ErrOrderEntryDuplicate if this form was already
// saved.
func (s *OrderEntryService) CreateEntry(ctx context.Context, tx pgx.Tx, e OrderEntry, reviewedFingerprint string, actor Actor) (*domain.Order, error) {
	if e.Notify && s.rev.enqueuer == nil {
		return nil, fmt.Errorf("create order entry: notify requested but no enqueuer wired")
	}
	if !validOrderEntryRef(e.Ref) {
		return nil, ErrOrderEntryStale
	}
	// Before anything else: a second save of a new customer's order would
	// otherwise be refused for the customer the first save made.
	switch _, err := s.rev.orders.GetOrderByNumberAsStaff(ctx, tx, e.Number()); {
	case err == nil:
		return nil, ErrOrderEntryDuplicate
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, fmt.Errorf("look for saved order: %w", err)
	}

	r, err := s.resolve(ctx, tx, e)
	if err != nil {
		return nil, err
	}
	if r.plan.Fingerprint != reviewedFingerprint {
		return nil, ErrOrderEntryStale
	}
	if e.Paid && e.StripePaymentIntentID != "" {
		switch _, err := s.rev.orders.GetOrderByStripePaymentIntentIDAsStaff(ctx, tx, e.StripePaymentIntentID); {
		case err == nil:
			return nil, ErrOrderEntryPayment
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, fmt.Errorf("look for stripe payment: %w", err)
		}
	}

	customer := r.customer
	if customer.ID == uuid.Nil {
		if customer, err = s.customers.CreateRetail(ctx, tx, e.Email, e.FirstName, e.LastName, nil); err != nil {
			return nil, err
		}
	}
	addressID, err := s.saveAddress(ctx, tx, e, r.address, customer.ID, actor)
	if err != nil {
		return nil, err
	}

	// Confirmed, never pending: the abandoned-checkout sweep cancels a pending
	// order that is still unpaid a day later.
	payment := domain.PaymentStatusAwaiting
	switch {
	case e.Paid:
		payment = domain.PaymentStatusCaptured
	case e.Channel == domain.OrderChannelWholesale:
		payment = domain.PaymentStatusPendingInvoice
	}
	placedAt := time.Now()
	scheduled, run := scheduleLocalDelivery(ctx, tx, s.shipping, &e.Method, placedAt, s.merchantTZ)
	var notes *string
	if e.Notes != "" {
		notes = &e.Notes
	}
	order, err := s.rev.orders.CreateOrder(ctx, tx, store.CreateOrderParams{
		Number:                e.Number(),
		CustomerID:            &customer.ID,
		Channel:               e.Channel,
		Status:                domain.OrderStatusConfirmed,
		PaymentStatus:         payment,
		FulfillmentStatus:     domain.FulfillmentStatusUnfulfilled,
		CurrencyCode:          "USD",
		Subtotal:              r.plan.Subtotal,
		DiscountTotal:         r.plan.Discount,
		ShippingTotal:         r.plan.Shipping,
		TaxTotal:              r.plan.Tax,
		Total:                 r.plan.Total,
		ShippingAddressID:     addressID,
		BillingAddressID:      addressID,
		ShippingMethod:        &e.Method,
		ScheduledDeliveryDate: scheduled,
		DeliveryRunDate:       run,
		Notes:                 notes,
		Metadata:              map[string]any{domain.OrderMetadataManual: true},
		PlacedAt:              placedAt,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
			// Two saves of one form at the same moment.
			return nil, ErrOrderEntryDuplicate
		}
		return nil, fmt.Errorf("create order: %w", err)
	}

	if e.Paid && e.StripePaymentIntentID != "" {
		if _, err := s.rev.orders.UpdateOrderStripePaymentIntentID(ctx, tx, order.ID, e.StripePaymentIntentID); err != nil {
			return nil, fmt.Errorf("set stripe payment intent id: %w", err)
		}
	}
	if e.PONumber != "" && e.Channel == domain.OrderChannelWholesale {
		if err := s.rev.orders.SetCustomerPONumber(ctx, tx, order.ID, e.PONumber); err != nil {
			return nil, fmt.Errorf("set PO number: %w", err)
		}
	}
	for _, l := range r.plan.Lines {
		if _, err := s.rev.orders.CreateLineItem(ctx, tx, store.CreateLineItemParams{
			OrderID:   order.ID,
			VariantID: l.VariantID,
			Quantity:  l.Quantity,
			UnitPrice: l.UnitPrice,
			Subtotal:  l.Total,
			Total:     l.Total,
		}); err != nil {
			return nil, fmt.Errorf("create line item: %w", err)
		}
	}

	typedPrices := map[string]int{}
	for i, l := range e.Lines {
		if l.UnitPrice != nil {
			typedPrices[r.plan.Lines[i].SKU] = *l.UnitPrice
		}
	}
	if err := s.rev.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditOrderCreated,
		ResourceType: "order",
		ResourceID:   order.ID,
		After:        order,
		Metadata: map[string]any{
			domain.OrderMetadataManual: true,
			"typed_unit_prices":        typedPrices,
			"typed_shipping":           e.Shipping != nil,
			"typed_tax":                e.Tax != nil,
			"customer_emailed":         e.Notify,
		},
	}); err != nil {
		return nil, fmt.Errorf("audit order created: %w", err)
	}

	if e.Notify {
		if err := s.rev.enqueuer.EnqueueOrderConfirm(ctx, tx, order.ID, customer.ID); err != nil {
			return nil, fmt.Errorf("enqueue order confirmation: %w", err)
		}
	}
	return order, nil
}

// saveAddress returns the ID of the address to put on the order, writing it
// first unless it was a saved one.
func (s *OrderEntryService) saveAddress(ctx context.Context, tx pgx.Tx, e OrderEntry, a *domain.Address, customerID uuid.UUID, actor Actor) (uuid.UUID, error) {
	if e.AddressID != nil {
		return a.ID, nil
	}
	p := store.CreateAddressParams{
		FirstName:   a.FirstName,
		LastName:    a.LastName,
		Company:     a.Company,
		Line1:       a.Line1,
		Line2:       a.Line2,
		City:        a.City,
		State:       a.State,
		PostalCode:  a.PostalCode,
		CountryCode: a.CountryCode,
	}
	var saved *domain.Address
	var err error
	if e.ShopAddress {
		// The shop's address, so it stays out of the customer's address book.
		saved, err = s.customers.CreateAddress(ctx, tx, p, actor)
	} else {
		saved, err = s.customers.FindOrCreateAddress(ctx, tx, customerID, p, actor)
	}
	if err != nil {
		return uuid.Nil, err
	}
	return saved.ID, nil
}
