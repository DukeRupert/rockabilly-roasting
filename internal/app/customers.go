package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
)

// CustomerService contains business logic for customer management.
type CustomerService struct {
	customers *store.CustomerStore
	audit     *audit.AuditWriter
	metrics   *metrics.Registry
}

// NewCustomerService creates a new CustomerService.
func NewCustomerService(customers *store.CustomerStore, audit *audit.AuditWriter, metrics *metrics.Registry) *CustomerService {
	return &CustomerService{
		customers: customers,
		audit:     audit,
		metrics:   metrics,
	}
}

// --- Self-service methods (no audit) ---

// GetCustomer returns a customer by ID.
func (s *CustomerService) GetCustomer(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.Customer, error) {
	c, err := s.customers.GetByID(ctx, tx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrCustomerNotFound
		}
		return nil, fmt.Errorf("get customer: %w", err)
	}
	return c, nil
}

// GetCustomerByEmail returns a customer by email. The address is normalized
// first, so callers may pass raw user input.
func (s *CustomerService) GetCustomerByEmail(ctx context.Context, tx pgx.Tx, email string) (*domain.Customer, error) {
	c, err := s.customers.GetByEmail(ctx, tx, domain.NormalizeEmail(email))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrCustomerNotFound
		}
		return nil, fmt.Errorf("get customer by email: %w", err)
	}
	return c, nil
}

// UpdateName updates a customer's first and last name.
func (s *CustomerService) UpdateName(ctx context.Context, tx pgx.Tx, id uuid.UUID, firstName, lastName string) (*domain.Customer, error) {
	c, err := s.customers.UpdateName(ctx, tx, id, firstName, lastName)
	if err != nil {
		return nil, fmt.Errorf("update name: %w", err)
	}
	return c, nil
}

// UpdateEmail updates a customer's email after checking uniqueness. Normalizing
// before both the uniqueness probe and the write keeps the check honest: without
// it, "Info@x.com" would pass a lookup for "info@x.com" and create a duplicate.
func (s *CustomerService) UpdateEmail(ctx context.Context, tx pgx.Tx, id uuid.UUID, email string) (*domain.Customer, error) {
	email = domain.NormalizeEmail(email)

	existing, err := s.customers.GetByEmail(ctx, tx, email)
	if err == nil && existing.ID != id {
		return nil, ErrEmailAlreadyExists
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("check email uniqueness: %w", err)
	}

	c, err := s.customers.UpdateEmail(ctx, tx, id, email)
	if err != nil {
		return nil, fmt.Errorf("update email: %w", err)
	}
	return c, nil
}

// UpdateEmailAsStaff changes a customer's sign-in address on their behalf and
// records who did it. Staff use this when a customer loses access to the
// address on file — the account, its orders, and its subscriptions all stay
// put; only the address moves.
//
// Two things separate it from the self-service UpdateEmail above:
//
//   - It audits. A staff-driven address change is the first half of an account
//     takeover (change the address, then send a reset link to it), so the
//     before/after pair and the actor need to survive in the trail.
//   - It clears email_verified. Verification is a claim about a specific
//     address; carrying a "yes" over to an address nobody has proven would be a
//     lie, and the unverified badge is the only signal staff get that a typo'd
//     address is silently swallowing the customer's mail. Staff re-establish it
//     with SendVerificationEmailAsStaff, which asks the customer to confirm the
//     address rather than to reset a password they never lost.
//
// A no-op change (same address after normalizing) returns the customer
// untouched rather than writing an audit row that says nothing happened.
func (s *CustomerService) UpdateEmailAsStaff(ctx context.Context, tx pgx.Tx, id uuid.UUID, email string, actor Actor) (*domain.Customer, error) {
	before, err := s.GetCustomer(ctx, tx, id)
	if err != nil {
		return nil, err
	}

	if domain.NormalizeEmail(email) == before.Email {
		return before, nil
	}

	c, err := s.UpdateEmail(ctx, tx, id, email)
	if err != nil {
		return nil, err
	}

	if before.EmailVerified {
		if err := s.customers.UpdateEmailVerified(ctx, tx, id, false); err != nil {
			return nil, fmt.Errorf("clear email verification: %w", err)
		}
		c.EmailVerified = false
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerEmailUpdated,
		ResourceType: "customer",
		ResourceID:   id,
		After:        map[string]any{"email": c.Email, "email_verified": c.EmailVerified},
		Metadata:     map[string]any{"previous_email": before.Email},
	}); err != nil {
		return nil, fmt.Errorf("record email update audit: %w", err)
	}

	return c, nil
}

// UpdatePhone updates a customer's phone number. Pass nil (or empty after
// trimming) to clear it. Records a customer.phone_updated audit entry on every
// successful update — including self-service edits, unlike UpdateName /
// UpdateEmail. Phone gates outbound order notifications, so a clear trail of
// who set the destination number is worth the extra audit row.
func (s *CustomerService) UpdatePhone(ctx context.Context, tx pgx.Tx, id uuid.UUID, phone *string, actor Actor) (*domain.Customer, error) {
	c, err := s.customers.UpdatePhone(ctx, tx, id, phone)
	if err != nil {
		return nil, fmt.Errorf("update phone: %w", err)
	}
	after := map[string]any{"phone": nil}
	if phone != nil {
		after["phone"] = *phone
	}
	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerPhoneUpdated,
		ResourceType: "customer",
		ResourceID:   id,
		After:        after,
	}); err != nil {
		return nil, fmt.Errorf("record phone update audit: %w", err)
	}
	return c, nil
}

// validPreferredFulfillment reports an error if method is not a settable
// fulfillment preference. nil (clear the preference, back to "ask each time")
// is always valid; otherwise it must be pickup, local delivery, or shipped —
// the last being an explicit opt-in to have local-eligible orders mailed rather
// than delivered/picked up. Eligibility for a given method is enforced at
// render time and re-checked at renewal, so an ineligible saved value is
// harmless (renewal falls back), not an error here.
func validPreferredFulfillment(method *domain.ShippingMethod) error {
	if method == nil {
		return nil
	}
	switch *method {
	case domain.ShippingMethodPickup, domain.ShippingMethodLocalDelivery, domain.ShippingMethodShipped:
		return nil
	default:
		return fmt.Errorf("invalid fulfillment preference: %s", *method)
	}
}

// UpdatePreferredLocalFulfillmentSelf is the customer-initiated path (no
// audit). The audited staff path is UpdatePreferredLocalFulfillment, below.
// Pass nil to clear the preference back to "ask each time".
func (s *CustomerService) UpdatePreferredLocalFulfillmentSelf(ctx context.Context, tx pgx.Tx, id uuid.UUID, method *domain.ShippingMethod) error {
	if err := validPreferredFulfillment(method); err != nil {
		return err
	}
	if err := s.customers.UpdatePreferredLocalFulfillment(ctx, tx, id, method); err != nil {
		return fmt.Errorf("update preferred local fulfillment: %w", err)
	}
	return nil
}

// VerifyEmail marks a customer's email as verified.
func (s *CustomerService) VerifyEmail(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := s.customers.UpdateEmailVerified(ctx, tx, id, true); err != nil {
		return fmt.Errorf("verify email: %w", err)
	}
	return nil
}

// CreateRetail creates a retail customer with the given email and name (no password).
// Phone is optional; it's persisted on creation so pickup customers can be
// reached when their order is ready, but the checkout form leaves it blank
// for callers who just want a guest account.
func (s *CustomerService) CreateRetail(ctx context.Context, tx pgx.Tx, email, firstName, lastName string, phone *string) (*domain.Customer, error) {
	c, err := s.customers.Create(ctx, tx, store.CreateCustomerParams{
		Email:     domain.NormalizeEmail(email),
		FirstName: firstName,
		LastName:  lastName,
		Phone:     phone,
	})
	if err != nil {
		return nil, fmt.Errorf("create guest customer: %w", err)
	}
	return c, nil
}

// GetAddressByIDAsStaff returns an address by ID (no customer scoping).
func (s *CustomerService) GetAddressByIDAsStaff(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.Address, error) {
	addr, err := s.customers.GetAddressByIDAsStaff(ctx, tx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAddressNotFound
		}
		return nil, fmt.Errorf("get address by id: %w", err)
	}
	return addr, nil
}

// --- Staff-initiated methods (audited) ---

// UpdatePriceList sets a customer's assigned price list and records an audit
// entry. Pass nil to clear the assignment (falls back to base pricing).
func (s *CustomerService) UpdatePriceList(ctx context.Context, tx pgx.Tx, id uuid.UUID, priceListID *uuid.UUID, actor Actor) error {
	if err := s.customers.UpdatePriceList(ctx, tx, id, priceListID); err != nil {
		return fmt.Errorf("update price list: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerPriceListUpdated,
		ResourceType: "customer",
		ResourceID:   id,
		After:        map[string]any{"price_list_id": priceListID},
	}); err != nil {
		return fmt.Errorf("audit price list updated: %w", err)
	}

	return nil
}

// GrantTaxExemption grants tax exemption to a customer and records an audit entry.
func (s *CustomerService) GrantTaxExemption(ctx context.Context, tx pgx.Tx, id uuid.UUID, reason string, actor Actor) error {
	if err := s.customers.UpdateTaxExempt(ctx, tx, id, true, &reason); err != nil {
		return fmt.Errorf("grant tax exemption: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerTaxExemptionGranted,
		ResourceType: "customer",
		ResourceID:   id,
		After:        map[string]any{"tax_exempt": true, "reason": reason},
	}); err != nil {
		return fmt.Errorf("audit tax exemption granted: %w", err)
	}

	return nil
}

// RevokeTaxExemption revokes tax exemption from a customer and records an audit entry.
func (s *CustomerService) RevokeTaxExemption(ctx context.Context, tx pgx.Tx, id uuid.UUID, actor Actor) error {
	if err := s.customers.UpdateTaxExempt(ctx, tx, id, false, nil); err != nil {
		return fmt.Errorf("revoke tax exemption: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerTaxExemptionRevoked,
		ResourceType: "customer",
		ResourceID:   id,
		After:        map[string]any{"tax_exempt": false},
	}); err != nil {
		return fmt.Errorf("audit tax exemption revoked: %w", err)
	}

	return nil
}

// ListCustomers returns customers matching the given filter.
func (s *CustomerService) ListCustomers(ctx context.Context, tx pgx.Tx, f store.CustomerFilter) ([]domain.Customer, error) {
	customers, err := s.customers.List(ctx, tx, f)
	if err != nil {
		return nil, fmt.Errorf("list customers: %w", err)
	}
	return customers, nil
}

// CountCustomers returns the number of customers matching the given filter.
func (s *CustomerService) CountCustomers(ctx context.Context, tx pgx.Tx, f store.CustomerFilter) (int, error) {
	count, err := s.customers.CountCustomers(ctx, tx, f)
	if err != nil {
		return 0, fmt.Errorf("count customers: %w", err)
	}
	return count, nil
}

// SuggestCustomers returns fuzzy (trigram) matches for a search term, best
// match first. Intended as the "did you mean" fallback when an exact search
// returns nothing — see store.SuggestCustomers for why it ignores filters.
func (s *CustomerService) SuggestCustomers(ctx context.Context, tx pgx.Tx, term string, limit int) ([]domain.Customer, error) {
	customers, err := s.customers.SuggestCustomers(ctx, tx, term, limit)
	if err != nil {
		return nil, fmt.Errorf("suggest customers: %w", err)
	}
	return customers, nil
}

// CountAddresses returns the number of addresses for a customer.
func (s *CustomerService) CountAddresses(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) (int, error) {
	count, err := s.customers.CountAddresses(ctx, tx, customerID)
	if err != nil {
		return 0, fmt.Errorf("count addresses: %w", err)
	}
	return count, nil
}

// LinkStripeCustomerID records the Stripe customer ID on a customer record.
// This is system-initiated (after a successful payment intent) and is audited
// with a SystemActor so the linkage is traceable.
func (s *CustomerService) LinkStripeCustomerID(ctx context.Context, tx pgx.Tx, id uuid.UUID, stripeCustomerID string) error {
	if _, err := s.customers.UpdateStripeCustomerID(ctx, tx, id, stripeCustomerID); err != nil {
		return fmt.Errorf("link stripe customer id: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    domain.AuditActorTypeSystem,
		ActorName:    "stripe_checkout",
		Action:       audit.AuditCustomerStripeIDLinked,
		ResourceType: "customer",
		ResourceID:   id,
		After:        map[string]any{"stripe_customer_id": stripeCustomerID},
	}); err != nil {
		return fmt.Errorf("audit stripe id linked: %w", err)
	}
	return nil
}

// UpdatePaymentTerms sets a customer's NET payment terms (days) and records
// an audit entry. Pass nil to clear the terms.
func (s *CustomerService) UpdatePaymentTerms(ctx context.Context, tx pgx.Tx, id uuid.UUID, days *int, actor Actor) error {
	if err := s.customers.UpdatePaymentTerms(ctx, tx, id, days); err != nil {
		return fmt.Errorf("update payment terms: %w", err)
	}

	after := map[string]any{"payment_terms_days": nil}
	if days != nil {
		after["payment_terms_days"] = *days
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerPaymentTermsUpdated,
		ResourceType: "customer",
		ResourceID:   id,
		After:        after,
	}); err != nil {
		return fmt.Errorf("audit payment terms updated: %w", err)
	}
	return nil
}

// UpdateBillingMethod sets a customer's billing method and records an audit entry.
func (s *CustomerService) UpdateBillingMethod(ctx context.Context, tx pgx.Tx, id uuid.UUID, method domain.BillingMethod, actor Actor) error {
	if err := s.customers.UpdateBillingMethod(ctx, tx, id, method); err != nil {
		return fmt.Errorf("update billing method: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerBillingMethodUpdated,
		ResourceType: "customer",
		ResourceID:   id,
		After:        map[string]any{"billing_method": string(method)},
	}); err != nil {
		return fmt.Errorf("audit billing method updated: %w", err)
	}
	return nil
}

// UpdatePreferredLocalFulfillment is the staff-initiated path: same write as
// the self-service variant but additionally records an audit entry. Pass nil
// to clear the preference back to "ask each time".
func (s *CustomerService) UpdatePreferredLocalFulfillment(ctx context.Context, tx pgx.Tx, id uuid.UUID, method *domain.ShippingMethod, actor Actor) error {
	if err := validPreferredFulfillment(method); err != nil {
		return err
	}
	if err := s.customers.UpdatePreferredLocalFulfillment(ctx, tx, id, method); err != nil {
		return fmt.Errorf("update preferred local fulfillment: %w", err)
	}

	after := map[string]any{"preferred_local_fulfillment": nil}
	if method != nil {
		after["preferred_local_fulfillment"] = string(*method)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerLocalFulfillmentUpdated,
		ResourceType: "customer",
		ResourceID:   id,
		After:        after,
	}); err != nil {
		return fmt.Errorf("audit preferred local fulfillment updated: %w", err)
	}
	return nil
}

// --- Address methods ---

// normalizeAddressParams returns a copy of p with State, PostalCode and
// CountryCode reduced to their canonical spelling.
//
// Only those three fields are rewritten. Names, line1 and city are stored as
// the customer typed them -- they appear on a shipping label, and lowercasing
// or re-spacing them would damage user-visible output to serve a comparison.
// The case- and space-insensitivity those fields need lives inside
// domain.AddressKey, which folds for comparison without touching storage.
func normalizeAddressParams(p store.CreateAddressParams) store.CreateAddressParams {
	p.CountryCode = domain.NormalizeCountryCode(p.CountryCode)
	p.State = domain.NormalizeState(p.State)
	p.PostalCode = domain.NormalizePostalCode(p.PostalCode, p.CountryCode)
	return p
}

// validateAddressParams refuses an address no carrier could deliver to. It
// runs after normalizeAddressParams in every CustomerService method that
// writes an address row, so a form that forgets to check cannot store one.
// The one-off importers under cmd/ write through the store directly and are
// not covered. A blank country is read as
// US, the only country the shop's forms submit.
func validateAddressParams(p store.CreateAddressParams) error {
	country := p.CountryCode
	if country == "" {
		country = "US"
	}
	if !domain.ValidPostalCode(p.PostalCode, country) {
		return ErrInvalidPostalCode
	}
	return nil
}

// addressForKey projects create-params onto the domain.Address shape so they
// can be keyed against stored rows. Only the fields domain.AddressKey reads are
// carried across.
func addressForKey(p store.CreateAddressParams) domain.Address {
	return domain.Address{
		FirstName:   p.FirstName,
		LastName:    p.LastName,
		Line1:       p.Line1,
		Line2:       p.Line2,
		City:        p.City,
		State:       p.State,
		PostalCode:  p.PostalCode,
		CountryCode: p.CountryCode,
	}
}

// CreateAddress creates a new address and records an audit entry.
//
// Always inserts. It normalizes but does not deduplicate, so the name stays
// honest and the customer.address_added audit entry always corresponds to a row
// that was in fact added. Callers writing an address as a side effect of
// something else -- placing an order, siting a machine -- want
// FindOrCreateAddress instead.
//
// Guarantees the stored row is canonical: State, PostalCode and CountryCode are
// normalized here rather than at the call sites, so no caller can write a
// non-canonical address and none has to remember to ask.
func (s *CustomerService) CreateAddress(ctx context.Context, tx pgx.Tx, p store.CreateAddressParams, actor Actor) (*domain.Address, error) {
	p = normalizeAddressParams(p)
	if err := validateAddressParams(p); err != nil {
		return nil, err
	}

	addr, err := s.customers.CreateAddress(ctx, tx, p)
	if err != nil {
		return nil, fmt.Errorf("create address: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerAddressAdded,
		ResourceType: "address",
		ResourceID:   addr.ID,
		After:        addr,
	}); err != nil {
		return nil, fmt.Errorf("audit address created: %w", err)
	}

	return addr, nil
}

// FindOrCreateAddress returns the customer's existing row for this destination
// if they already have one, and creates it otherwise.
//
// This is the call for every path where an address arrives as a side effect of
// doing something else: checkout, wholesale checkout, subscribe, an admin
// manual order, siting a machine. Those paths run once per order, so calling
// CreateAddress from them fills a returning customer's address book with copies
// of one house.
//
// Matching is by domain.AddressKey, which normalizes both sides. That is
// load-bearing: rows written before canonicalization shipped are still in the
// table spelled "Idaho / 83201-6529", and matching a fresh submission against
// one of those legacy rows is the only reason this works without a backfill.
//
// On a match the existing address is returned UNMODIFIED and no audit entry is
// recorded -- nothing changed. IsDefault especially is left alone: siting a
// machine at an address the customer already has must never promote or demote
// where their coffee gets sent. On no match it delegates to CreateAddress,
// audit entry and all.
//
// Dedup is scoped to one customer. It never matches another customer's rows or
// rows with a NULL customer_id.
func (s *CustomerService) FindOrCreateAddress(ctx context.Context, tx pgx.Tx, customerID uuid.UUID, p store.CreateAddressParams, actor Actor) (*domain.Address, error) {
	if customerID == uuid.Nil {
		return nil, fmt.Errorf("find or create address: customer id is required")
	}
	// A mismatch here would match against one customer's address book and then
	// write the row onto another's, so it is a caller bug worth failing on
	// rather than quietly resolving in either direction.
	if p.CustomerID != nil && *p.CustomerID != customerID {
		return nil, fmt.Errorf("find or create address: params customer %s does not match scope %s", *p.CustomerID, customerID)
	}
	p.CustomerID = &customerID

	p = normalizeAddressParams(p)
	// Validate before matching, not only in CreateAddress: a legacy row that
	// already holds a bad ZIP would otherwise be matched and handed back.
	if err := validateAddressParams(p); err != nil {
		return nil, err
	}
	key := domain.AddressKey(addressForKey(p))

	existing, err := s.customers.ListAddresses(ctx, tx, customerID)
	if err != nil {
		return nil, fmt.Errorf("find or create address: list addresses: %w", err)
	}
	for i := range existing {
		if domain.AddressKey(existing[i]) == key {
			return &existing[i], nil
		}
	}

	return s.CreateAddress(ctx, tx, p, actor)
}

// FindOrCreateExactAddress is FindOrCreateAddress for a person correcting an
// address by hand. It reuses a saved row only when every field that prints
// on a label is exactly what was typed (state, ZIP and country after
// normalization), and creates a row otherwise.
//
// FindOrCreateAddress matches by domain.AddressKey, which ignores Company and
// folds case and spacing. That is right for checkout dedup and wrong here: a
// correction that only adds a company or fixes capitalisation would match the
// row it set out to fix and change nothing.
func (s *CustomerService) FindOrCreateExactAddress(ctx context.Context, tx pgx.Tx, customerID uuid.UUID, p store.CreateAddressParams, actor Actor) (*domain.Address, error) {
	if customerID == uuid.Nil {
		return nil, fmt.Errorf("find or create exact address: customer id is required")
	}
	p.CustomerID = &customerID
	p = normalizeAddressParams(p)
	if err := validateAddressParams(p); err != nil {
		return nil, err
	}

	existing, err := s.customers.ListAddresses(ctx, tx, customerID)
	if err != nil {
		return nil, fmt.Errorf("find or create exact address: list addresses: %w", err)
	}
	for i := range existing {
		if sameLabelFields(existing[i], p) {
			return &existing[i], nil
		}
	}
	return s.CreateAddress(ctx, tx, p, actor)
}

// sameLabelFields reports whether a stored address prints exactly as p would.
// p must already be normalized. Absent and empty optional lines are equal.
func sameLabelFields(a domain.Address, p store.CreateAddressParams) bool {
	opt := func(v *string) string {
		if v == nil {
			return ""
		}
		return *v
	}
	return a.FirstName == p.FirstName &&
		a.LastName == p.LastName &&
		opt(a.Company) == opt(p.Company) &&
		a.Line1 == p.Line1 &&
		opt(a.Line2) == opt(p.Line2) &&
		a.City == p.City &&
		a.State == p.State &&
		a.PostalCode == p.PostalCode &&
		a.CountryCode == p.CountryCode
}

// GetAddress returns an address by ID, scoped to a customer.
func (s *CustomerService) GetAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID) (*domain.Address, error) {
	addr, err := s.customers.GetAddress(ctx, tx, id, customerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAddressNotFound
		}
		return nil, fmt.Errorf("get address: %w", err)
	}
	return addr, nil
}

// ListAddresses returns all addresses for a customer.
func (s *CustomerService) ListAddresses(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) ([]domain.Address, error) {
	addrs, err := s.customers.ListAddresses(ctx, tx, customerID)
	if err != nil {
		return nil, fmt.Errorf("list addresses: %w", err)
	}
	return addrs, nil
}

// UpdateAddress updates an address's fields, scoped to a customer, and records an audit entry.
//
// Normalizes before writing, for the same reason CreateAddress does: an edit
// that reintroduced "Idaho" would put a row back outside the canonical set and
// start a fresh duplicate lineage on the customer's next order.
func (s *CustomerService) UpdateAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID, p store.CreateAddressParams, actor Actor) (*domain.Address, error) {
	p = normalizeAddressParams(p)
	if err := validateAddressParams(p); err != nil {
		return nil, err
	}

	addr, err := s.customers.UpdateAddress(ctx, tx, id, customerID, p)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAddressNotFound
		}
		return nil, fmt.Errorf("update address: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerAddressUpdated,
		ResourceType: "address",
		ResourceID:   id,
		After:        addr,
	}); err != nil {
		return nil, fmt.Errorf("audit address updated: %w", err)
	}

	return addr, nil
}

// SetDefaultAddress sets an address as the default for a customer.
func (s *CustomerService) SetDefaultAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID) error {
	if err := s.customers.SetDefaultAddress(ctx, tx, id, customerID); err != nil {
		return fmt.Errorf("set default address: %w", err)
	}
	return nil
}

// DeleteAddress removes an address, scoped to a customer, and records an audit
// entry. One that past orders point at is hidden from the customer rather than
// deleted. Returns ErrAddressHasSubscription while a live subscription ships
// there.
func (s *CustomerService) DeleteAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID, actor Actor) error {
	live, err := s.customers.CountLiveSubscriptionsAtAddress(ctx, tx, id, customerID)
	if err != nil {
		return err
	}
	if live > 0 {
		return ErrAddressHasSubscription
	}

	if err := s.customers.DeleteAddress(ctx, tx, id, customerID); err != nil {
		return fmt.Errorf("delete address: %w", err)
	}

	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditCustomerAddressDeleted,
		ResourceType: "address",
		ResourceID:   id,
	}); err != nil {
		return fmt.Errorf("audit address deleted: %w", err)
	}

	return nil
}
