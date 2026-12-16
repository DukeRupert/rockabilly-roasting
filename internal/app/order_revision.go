package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/tax"
	"github.com/dukerupert/hiri/internal/store"
)

// OrderRevisionService lets staff change what a wholesale order holds after it
// was placed: switch a line to another size or grind, change a quantity, add a
// line, or remove one. Changed and added lines are repriced at what the
// customer would pay today; untouched lines keep the price they were sold at.
//
// It is deliberately narrow. Only a wholesale order that is still waiting to
// be invoiced, has no invoice in QuickBooks or Hiri, and has not been packed
// can be revised, because then no money has moved and nothing downstream has
// copied the order's numbers yet: revising is rewriting numbers, nothing more.
// A paid retail order would need Stripe to charge or refund the difference,
// which this does not attempt. The same-price grind swap
// (OrderService.ChangeLineItemVariant) still covers those.
//
// Staff review a revision before saving it. PlanRevision prices the proposal
// without writing; ApplyRevision prices it again and refuses unless the result
// matches the fingerprint of the plan staff looked at, so nobody saves a total
// they were not shown.
type OrderRevisionService struct {
	orders    *store.OrderStore
	customers *store.CustomerStore
	catalog   *store.CatalogStore
	settings  *store.SettingsStore
	invoices  *store.InvoiceStore
	picks     *store.PickStore
	pricing   *PricingService
	audit     *audit.AuditWriter
	enqueuer  JobEnqueuer
}

// NewOrderRevisionService creates an OrderRevisionService.
func NewOrderRevisionService(
	orders *store.OrderStore,
	customers *store.CustomerStore,
	catalog *store.CatalogStore,
	settings *store.SettingsStore,
	invoices *store.InvoiceStore,
	pricing *PricingService,
	auditWriter *audit.AuditWriter,
) *OrderRevisionService {
	return &OrderRevisionService{
		orders:    orders,
		customers: customers,
		catalog:   catalog,
		settings:  settings,
		invoices:  invoices,
		picks:     store.NewPickStore(nil),
		pricing:   pricing,
		audit:     auditWriter,
	}
}

// WithEnqueuer wires the job enqueuer used to email the customer the revised
// order. Without it a revision still saves; asking to notify fails instead of
// silently sending nothing.
func (s *OrderRevisionService) WithEnqueuer(e JobEnqueuer) *OrderRevisionService {
	s.enqueuer = e
	return s
}

// OrderLineRevision is one row of a proposed revision. LineItemID is nil for a
// line being added. Remove drops an existing line; its other fields are then
// ignored.
type OrderLineRevision struct {
	LineItemID *uuid.UUID
	VariantID  uuid.UUID
	Quantity   int
	Remove     bool
}

// LineChange says what a revision does to one line.
type LineChange string

const (
	LineUnchanged LineChange = "unchanged"
	LineChanged   LineChange = "changed"
	LineAdded     LineChange = "added"
	LineRemoved   LineChange = "removed"
)

// RevisedLine is one line of a priced revision: where it ends up, and for an
// existing line, where it started.
type RevisedLine struct {
	LineItemID *uuid.UUID
	ProductID  uuid.UUID
	VariantID  uuid.UUID
	Label      string
	SKU        string
	Quantity   int
	UnitPrice  int
	Total      int
	Change     LineChange

	// Before is the line as it stands, nil for an added line.
	Before      *domain.LineItem
	BeforeLabel string
}

// LineRevisionPlan is a priced revision, ready to show or to save.
type LineRevisionPlan struct {
	Order *domain.Order
	// Lines lists every line in order: existing lines first, in their current
	// order (removed ones included, flagged), then added lines.
	Lines    []RevisedLine
	Subtotal int
	TaxTotal int
	Total    int
	// Warnings are things staff should know but may override, such as a line
	// below the variant's wholesale minimum.
	Warnings []string
	// Fingerprint identifies the order's current lines together with the
	// priced result. ApplyRevision refuses a fingerprint that no longer
	// matches.
	Fingerprint string
}

// HasChanges reports whether saving the plan would change anything.
func (p *LineRevisionPlan) HasChanges() bool {
	for _, l := range p.Lines {
		if l.Change != LineUnchanged {
			return true
		}
	}
	return p.Subtotal != p.Order.Subtotal || p.TaxTotal != p.Order.TaxTotal || p.Total != p.Order.Total
}

// RevisionVariant is one item staff may put on the order: a variant this
// customer can order on the wholesale channel.
type RevisionVariant struct {
	ID        uuid.UUID
	ProductID uuid.UUID
	Label     string // option summary, e.g. "5lb · Whole Bean"
	SKU       string
	// UnitPrice is the customer's price at quantity 1, for the picker only;
	// the plan prices the real quantity.
	UnitPrice int
}

// RevisionProduct groups the orderable variants of one product.
type RevisionProduct struct {
	ID       uuid.UUID
	Title    string
	Variants []RevisionVariant
}

// OrderRevisionBlocker returns why an order's lines cannot be revised, or ""
// when they can. hasInvoice is whether a Hiri invoice that is not voided
// exists for the order. The page shows this text where the edit link would
// be, so a missing link is never mistaken for a missing feature.
func OrderRevisionBlocker(o *domain.Order, hasInvoice bool) string {
	switch {
	case o.Channel != domain.OrderChannelWholesale:
		return "Only wholesale orders can have their lines changed. A retail order was charged at checkout, so changing it would mean charging or refunding the card."
	case o.Status == domain.OrderStatusCancelled || o.Status == domain.OrderStatusRefunded:
		return "This order is closed."
	case o.FulfillmentStatus != domain.FulfillmentStatusUnfulfilled:
		return "This order has been packed. Revert fulfillment first if the bags really have to change."
	case o.QBInvoiceID != nil || hasInvoice:
		return "This order has been invoiced. Change the invoice in QuickBooks; editing the order here would leave the two disagreeing."
	case o.PaymentStatus != domain.PaymentStatusPendingInvoice:
		return "This order is past the invoicing step, so its lines are fixed."
	case o.DiscountTotal != 0:
		return "This order carries a discount, which a revision cannot reprice."
	}
	return ""
}

// revisionContext is what planning needs, loaded once.
type revisionContext struct {
	order     *domain.Order
	customer  *domain.Customer
	lines     []domain.LineItem
	orderable map[uuid.UUID]RevisionVariant
	variants  map[uuid.UUID]*domain.Variant
	products  map[uuid.UUID]*domain.Product
}

// loadForRevision reads the order and refuses one that cannot be revised.
func (s *OrderRevisionService) loadForRevision(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) (*domain.Order, *domain.Customer, error) {
	order, err := s.orders.GetOrderByIDAsStaff(ctx, tx, orderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, ErrOrderNotFound
		}
		return nil, nil, fmt.Errorf("get order: %w", err)
	}
	hasInvoice, err := s.hasLiveInvoice(ctx, tx, order.ID)
	if err != nil {
		return nil, nil, err
	}
	if OrderRevisionBlocker(order, hasInvoice) != "" {
		return nil, nil, ErrOrderNotRevisable
	}
	if order.CustomerID == nil {
		return nil, nil, ErrOrderNotRevisable
	}
	customer, err := s.customers.GetByID(ctx, tx, *order.CustomerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, ErrCustomerNotFound
		}
		return nil, nil, fmt.Errorf("get customer: %w", err)
	}
	return order, customer, nil
}

// CanRevise reports whether the order's lines can be revised, and if not, why.
func (s *OrderRevisionService) CanRevise(ctx context.Context, tx pgx.Tx, order *domain.Order) (bool, string, error) {
	hasInvoice, err := s.hasLiveInvoice(ctx, tx, order.ID)
	if err != nil {
		return false, "", err
	}
	reason := OrderRevisionBlocker(order, hasInvoice)
	return reason == "", reason, nil
}

func (s *OrderRevisionService) hasLiveInvoice(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) (bool, error) {
	invs, err := s.invoices.ListByOrder(ctx, tx, orderID)
	if err != nil {
		return false, fmt.Errorf("list invoices for order: %w", err)
	}
	for _, inv := range invs {
		if inv.Status != domain.InvoiceStatusVoid {
			return true, nil
		}
	}
	return false, nil
}

// RevisionCatalog lists what this order's customer can order on the wholesale
// channel, grouped by product, alphabetically: the choices for swapping a line
// or adding one.
func (s *OrderRevisionService) RevisionCatalog(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) ([]RevisionProduct, error) {
	_, customer, err := s.loadForRevision(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	return s.orderableCatalog(ctx, tx, customer)
}

func (s *OrderRevisionService) orderableCatalog(ctx context.Context, tx pgx.Tx, customer *domain.Customer) ([]RevisionProduct, error) {
	customerID := customer.ID
	products, err := s.catalog.ListProducts(ctx, tx, store.ProductFilter{
		Status: ptrTo(domain.ProductStatusActive),
		Visibility: &store.VisibilityContext{
			IsWholesale: true,
			CustomerID:  &customerID,
		},
		Limit: 1000,
	})
	if err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}
	sort.Slice(products, func(i, j int) bool {
		return strings.ToLower(products[i].Title) < strings.ToLower(products[j].Title)
	})

	out := make([]RevisionProduct, 0, len(products))
	for _, p := range products {
		variants, err := s.catalog.ListActiveVariantsByProduct(ctx, tx, p.ID)
		if err != nil {
			return nil, fmt.Errorf("list variants for %s: %w", p.ID, err)
		}
		variants = domain.FilterVariantsForChannel(variants, domain.ChannelWholesale)
		if len(variants) == 0 {
			continue
		}
		rp := RevisionProduct{ID: p.ID, Title: p.Title}
		for _, v := range variants {
			label := v.SKU
			if labels, err := s.catalog.ListVariantOptionLabels(ctx, tx, v.ID); err == nil && len(labels) > 0 {
				label = strings.Join(labels, " · ")
			}
			price := 0
			if ladder, err := s.pricing.LadderForCustomer(ctx, tx, v.ID, customer.ID, "USD"); err == nil {
				price = ladder.UnitPriceAt(1)
			} else if !errors.Is(err, ErrPriceNotFound) {
				return nil, fmt.Errorf("price variant %s: %w", v.ID, err)
			} else {
				// No price at all: it cannot be sold, so it is not offered.
				continue
			}
			rp.Variants = append(rp.Variants, RevisionVariant{
				ID:        v.ID,
				ProductID: p.ID,
				Label:     label,
				SKU:       v.SKU,
				UnitPrice: price,
			})
		}
		if len(rp.Variants) > 0 {
			out = append(out, rp)
		}
	}
	return out, nil
}

// PlanRevision prices a proposed revision without writing anything. revs must
// name every existing line exactly once (to keep it, change it or remove it);
// rows without a LineItemID are added lines.
func (s *OrderRevisionService) PlanRevision(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, revs []OrderLineRevision) (*LineRevisionPlan, error) {
	order, customer, err := s.loadForRevision(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	return s.plan(ctx, tx, order, customer, revs)
}

func (s *OrderRevisionService) plan(ctx context.Context, tx pgx.Tx, order *domain.Order, customer *domain.Customer, revs []OrderLineRevision) (*LineRevisionPlan, error) {
	rc := &revisionContext{
		order:    order,
		customer: customer,
		variants: map[uuid.UUID]*domain.Variant{},
		products: map[uuid.UUID]*domain.Product{},
	}
	lines, err := s.orders.ListLineItems(ctx, tx, order.ID)
	if err != nil {
		return nil, fmt.Errorf("list line items: %w", err)
	}
	rc.lines = lines

	catalog, err := s.orderableCatalog(ctx, tx, customer)
	if err != nil {
		return nil, err
	}
	rc.orderable = map[uuid.UUID]RevisionVariant{}
	for _, p := range catalog {
		for _, v := range p.Variants {
			rc.orderable[v.ID] = v
		}
	}

	// Index the proposal by existing line; every existing line must be named.
	byLine := map[uuid.UUID]OrderLineRevision{}
	var added []OrderLineRevision
	existing := map[uuid.UUID]bool{}
	for _, li := range lines {
		existing[li.ID] = true
	}
	for _, r := range revs {
		if r.LineItemID == nil {
			added = append(added, r)
			continue
		}
		if !existing[*r.LineItemID] {
			return nil, ErrLineItemNotInOrder
		}
		if _, dup := byLine[*r.LineItemID]; dup {
			return nil, ErrLineItemNotInOrder
		}
		byLine[*r.LineItemID] = r
	}
	if len(byLine) != len(lines) {
		return nil, ErrOrderRevisionStale
	}

	plan := &LineRevisionPlan{Order: order}
	seen := map[uuid.UUID]bool{}
	kept := 0

	for i := range lines {
		li := lines[i]
		r := byLine[li.ID]
		beforeLabel, err := s.variantLabel(ctx, tx, rc, li.VariantID)
		if err != nil {
			return nil, err
		}
		id := li.ID
		if r.Remove {
			plan.Lines = append(plan.Lines, RevisedLine{
				LineItemID:  &id,
				VariantID:   li.VariantID,
				Label:       beforeLabel,
				Quantity:    li.Quantity,
				UnitPrice:   li.UnitPrice,
				Total:       li.Total,
				Change:      LineRemoved,
				Before:      &li,
				BeforeLabel: beforeLabel,
			})
			continue
		}
		if r.Quantity < 1 || r.Quantity > 999 {
			return nil, ErrOrderRevisionQuantity
		}
		if seen[r.VariantID] {
			return nil, ErrOrderRevisionDuplicate
		}
		seen[r.VariantID] = true
		kept++

		line := RevisedLine{
			LineItemID:  &id,
			VariantID:   r.VariantID,
			Quantity:    r.Quantity,
			Before:      &li,
			BeforeLabel: beforeLabel,
		}
		if r.VariantID == li.VariantID && r.Quantity == li.Quantity {
			// Untouched: it keeps the price it was sold at, even if the
			// customer's price list has moved since.
			line.Change = LineUnchanged
			line.UnitPrice = li.UnitPrice
			line.Total = li.Total
			line.Label = beforeLabel
		} else {
			if r.VariantID != li.VariantID {
				if _, ok := rc.orderable[r.VariantID]; !ok {
					return nil, ErrOrderRevisionVariant
				}
			}
			unit, err := s.unitPrice(ctx, tx, r.VariantID, customer.ID, r.Quantity)
			if err != nil {
				return nil, err
			}
			line.Change = LineChanged
			line.UnitPrice = unit
			line.Total = unit * r.Quantity
			if line.Label, err = s.variantLabel(ctx, tx, rc, r.VariantID); err != nil {
				return nil, err
			}
		}
		plan.Lines = append(plan.Lines, line)
	}

	for _, r := range added {
		if r.Remove {
			continue
		}
		if r.Quantity < 1 || r.Quantity > 999 {
			return nil, ErrOrderRevisionQuantity
		}
		if _, ok := rc.orderable[r.VariantID]; !ok {
			return nil, ErrOrderRevisionVariant
		}
		if seen[r.VariantID] {
			return nil, ErrOrderRevisionDuplicate
		}
		seen[r.VariantID] = true
		kept++
		unit, err := s.unitPrice(ctx, tx, r.VariantID, customer.ID, r.Quantity)
		if err != nil {
			return nil, err
		}
		label, err := s.variantLabel(ctx, tx, rc, r.VariantID)
		if err != nil {
			return nil, err
		}
		plan.Lines = append(plan.Lines, RevisedLine{
			VariantID: r.VariantID,
			Label:     label,
			Quantity:  r.Quantity,
			UnitPrice: unit,
			Total:     unit * r.Quantity,
			Change:    LineAdded,
		})
	}

	if kept == 0 {
		return nil, ErrOrderRevisionEmpty
	}

	// Fill SKU and product, and total up.
	for i := range plan.Lines {
		v, err := s.variant(ctx, tx, rc, plan.Lines[i].VariantID)
		if err != nil {
			return nil, err
		}
		plan.Lines[i].SKU = v.SKU
		plan.Lines[i].ProductID = v.ProductID
		if plan.Lines[i].Change != LineRemoved {
			plan.Subtotal += plan.Lines[i].Total
		}
	}

	taxTotal, err := s.tax(ctx, tx, rc, plan)
	if err != nil {
		return nil, err
	}
	plan.TaxTotal = taxTotal
	plan.Total = plan.Subtotal - order.DiscountTotal + order.ShippingTotal + plan.TaxTotal

	plan.Warnings = s.moqWarnings(rc, plan)
	plan.Fingerprint = revisionFingerprint(order, lines, plan)
	return plan, nil
}

// unitPrice is the customer's price for a variant at the quantity the line
// will hold, so volume breaks apply exactly as they would at checkout.
func (s *OrderRevisionService) unitPrice(ctx context.Context, tx pgx.Tx, variantID, customerID uuid.UUID, qty int) (int, error) {
	ladder, err := s.pricing.LadderForCustomer(ctx, tx, variantID, customerID, "USD")
	if err != nil {
		if errors.Is(err, ErrPriceNotFound) {
			return 0, ErrOrderRevisionVariant
		}
		return 0, fmt.Errorf("price variant: %w", err)
	}
	return ladder.UnitPriceAt(qty), nil
}

func (s *OrderRevisionService) variant(ctx context.Context, tx pgx.Tx, rc *revisionContext, id uuid.UUID) (*domain.Variant, error) {
	if v, ok := rc.variants[id]; ok {
		return v, nil
	}
	v, err := s.catalog.GetVariantByID(ctx, tx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrOrderRevisionVariant
		}
		return nil, fmt.Errorf("get variant: %w", err)
	}
	rc.variants[id] = v
	return v, nil
}

func (s *OrderRevisionService) product(ctx context.Context, tx pgx.Tx, rc *revisionContext, id uuid.UUID) (*domain.Product, error) {
	if p, ok := rc.products[id]; ok {
		return p, nil
	}
	p, err := s.catalog.GetProductByID(ctx, tx, id)
	if err != nil {
		return nil, fmt.Errorf("get product: %w", err)
	}
	rc.products[id] = p
	return p, nil
}

// variantLabel names a variant the way staff read it: "Cloud 9 — 5lb · Whole
// Bean".
func (s *OrderRevisionService) variantLabel(ctx context.Context, tx pgx.Tx, rc *revisionContext, id uuid.UUID) (string, error) {
	v, err := s.variant(ctx, tx, rc, id)
	if err != nil {
		return "", err
	}
	p, err := s.product(ctx, tx, rc, v.ProductID)
	if err != nil {
		return "", err
	}
	label := p.Title
	if labels, err := s.catalog.ListVariantOptionLabels(ctx, tx, id); err == nil && len(labels) > 0 {
		label += " — " + strings.Join(labels, " · ")
	}
	return label, nil
}

// tax recomputes the order's tax over the revised lines with the same rule
// wholesale checkout uses: each line taxable unless its product is exempt,
// nothing taxed for an exempt account, the rate applied by ship-to state.
func (s *OrderRevisionService) tax(ctx context.Context, tx pgx.Tx, rc *revisionContext, plan *LineRevisionPlan) (int, error) {
	cfg, err := s.settings.GetTaxConfig(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("get tax config: %w", err)
	}
	var items []domain.TaxLineItem
	for i, l := range plan.Lines {
		if l.Change == LineRemoved {
			continue
		}
		p, err := s.product(ctx, tx, rc, l.ProductID)
		if err != nil {
			return 0, err
		}
		items = append(items, domain.TaxLineItem{LineIndex: i, Subtotal: l.Total, TaxExempt: p.TaxExempt})
	}
	var shipState string
	if addr, err := s.customers.GetAddressByIDAsStaff(ctx, tx, rc.order.ShippingAddressID); err == nil {
		shipState = addr.State
	}
	result, err := taxCalculatorForConfig(cfg).Calculate(ctx, tax.TaxOrder{
		CustomerExempt: rc.customer.TaxExempt || rc.order.TaxExempt,
		ShippingState:  shipState,
		LineItems:      items,
	})
	if err != nil {
		return 0, fmt.Errorf("calculate tax: %w", err)
	}
	return result.TaxTotal, nil
}

// moqWarnings flags revised lines below a variant's wholesale minimum or off
// its multiple. Staff may save anyway: they are the ones who agreed it.
func (s *OrderRevisionService) moqWarnings(rc *revisionContext, plan *LineRevisionPlan) []string {
	var items []domain.CartItem
	var variants []domain.Variant
	labels := map[uuid.UUID]string{}
	for _, l := range plan.Lines {
		if l.Change == LineRemoved || l.Change == LineUnchanged {
			continue
		}
		items = append(items, domain.CartItem{VariantID: l.VariantID, Quantity: l.Quantity})
		if v, ok := rc.variants[l.VariantID]; ok {
			variants = append(variants, *v)
		}
		labels[l.VariantID] = l.Label
	}
	var out []string
	for _, v := range domain.ValidateWholesaleCart(items, variants) {
		name := labels[v.VariantID]
		if v.Multiple > 0 {
			out = append(out, fmt.Sprintf("%s: %d is not a multiple of %d, the wholesale pack size.", name, v.Ordered, v.Multiple))
		} else {
			out = append(out, fmt.Sprintf("%s: %d is below the wholesale minimum of %d.", name, v.Ordered, v.Minimum))
		}
	}
	return out
}

// revisionFingerprint hashes the order's lines as they stand plus the priced
// result, so a save can prove it is saving what staff reviewed, against the
// order as it was when they reviewed it.
func revisionFingerprint(order *domain.Order, current []domain.LineItem, plan *LineRevisionPlan) string {
	h := sha256.New()
	fmt.Fprintf(h, "order:%s:%d:%d:%d\n", order.ID, order.Subtotal, order.TaxTotal, order.Total)
	for _, li := range current {
		fmt.Fprintf(h, "cur:%s:%s:%d:%d\n", li.ID, li.VariantID, li.Quantity, li.UnitPrice)
	}
	for _, l := range plan.Lines {
		id := "new"
		if l.LineItemID != nil {
			id = l.LineItemID.String()
		}
		fmt.Fprintf(h, "rev:%s:%s:%d:%d:%s\n", id, l.VariantID, l.Quantity, l.UnitPrice, l.Change)
	}
	fmt.Fprintf(h, "tot:%d:%d:%d\n", plan.Subtotal, plan.TaxTotal, plan.Total)
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// ApplyRevision saves a revision staff reviewed. It prices the proposal again
// and refuses with ErrOrderRevisionStale unless the result matches
// reviewedFingerprint. With notify, the customer is emailed the updated order
// once the transaction commits.
func (s *OrderRevisionService) ApplyRevision(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, revs []OrderLineRevision, reviewedFingerprint string, notify bool, actor Actor) (*LineRevisionPlan, error) {
	if notify && s.enqueuer == nil {
		return nil, fmt.Errorf("apply order revision: notify requested but no enqueuer wired")
	}
	order, customer, err := s.loadForRevisionForUpdate(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	plan, err := s.plan(ctx, tx, order, customer, revs)
	if err != nil {
		return nil, err
	}
	if plan.Fingerprint != reviewedFingerprint {
		return nil, ErrOrderRevisionStale
	}
	if !plan.HasChanges() {
		return nil, ErrOrderRevisionNoChange
	}

	type auditLine struct {
		LineItemID *uuid.UUID `json:"line_item_id,omitempty"`
		SKU        string     `json:"sku"`
		Quantity   int        `json:"quantity"`
		UnitPrice  int        `json:"unit_price"`
		Change     LineChange `json:"change"`
		BeforeSKU  string     `json:"before_sku,omitempty"`
		BeforeQty  int        `json:"before_quantity,omitempty"`
		BeforeUnit int        `json:"before_unit_price,omitempty"`
	}
	var changes []auditLine

	for _, l := range plan.Lines {
		al := auditLine{LineItemID: l.LineItemID, SKU: l.SKU, Quantity: l.Quantity, UnitPrice: l.UnitPrice, Change: l.Change}
		if l.Before != nil {
			if bv, ok := s.variantSKU(ctx, tx, l.Before.VariantID); ok {
				al.BeforeSKU = bv
			}
			al.BeforeQty = l.Before.Quantity
			al.BeforeUnit = l.Before.UnitPrice
		}
		switch l.Change {
		case LineUnchanged:
			continue
		case LineRemoved:
			if err := s.orders.DeleteLineItem(ctx, tx, *l.LineItemID); err != nil {
				return nil, err
			}
		case LineChanged:
			if err := s.orders.UpdateLineItemLine(ctx, tx, *l.LineItemID, l.VariantID, l.Quantity, l.UnitPrice, l.Total, l.Total); err != nil {
				return nil, err
			}
			// Dealer's choice picks were made for the old bag and count;
			// they no longer describe this line.
			if err := s.picks.ReplacePicks(ctx, tx, *l.LineItemID, nil); err != nil {
				return nil, fmt.Errorf("clear picks: %w", err)
			}
		case LineAdded:
			if _, err := s.orders.CreateLineItem(ctx, tx, store.CreateLineItemParams{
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
		changes = append(changes, al)
	}

	if err := s.orders.UpdateOrderMoney(ctx, tx, order.ID, plan.Subtotal, plan.TaxTotal, plan.Total); err != nil {
		return nil, err
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditOrderLinesRevised,
		ResourceType: "order",
		ResourceID:   order.ID,
		Metadata: map[string]any{
			"order_number":     order.Number,
			"lines":            changes,
			"old_subtotal":     order.Subtotal,
			"old_tax_total":    order.TaxTotal,
			"old_total":        order.Total,
			"new_subtotal":     plan.Subtotal,
			"new_tax_total":    plan.TaxTotal,
			"new_total":        plan.Total,
			"customer_emailed": notify,
		},
	}); err != nil {
		return nil, fmt.Errorf("audit order lines revised: %w", err)
	}

	if notify {
		if err := s.enqueuer.EnqueueOrderUpdated(ctx, tx, order.ID, customer.ID); err != nil {
			return nil, fmt.Errorf("enqueue order updated email: %w", err)
		}
	}
	return plan, nil
}

func (s *OrderRevisionService) variantSKU(ctx context.Context, tx pgx.Tx, variantID uuid.UUID) (string, bool) {
	v, err := s.catalog.GetVariantByID(ctx, tx, variantID)
	if err != nil {
		return "", false
	}
	return v.SKU, true
}

// loadForRevisionForUpdate is loadForRevision with the order row locked, so
// two staff saving at once serialize and the second sees a stale fingerprint.
func (s *OrderRevisionService) loadForRevisionForUpdate(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) (*domain.Order, *domain.Customer, error) {
	if _, err := s.orders.GetOrderByIDForUpdate(ctx, tx, orderID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, ErrOrderNotFound
		}
		return nil, nil, fmt.Errorf("lock order: %w", err)
	}
	return s.loadForRevision(ctx, tx, orderID)
}
