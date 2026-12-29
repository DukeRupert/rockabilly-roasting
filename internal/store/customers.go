package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store/sqlcgen"
)

// pgForeignKeyViolation is the Postgres error code for a foreign key violation.
const pgForeignKeyViolation = "23503"

// CustomerStore provides database access for customers and addresses.
type CustomerStore struct{}

// NewCustomerStore creates a new CustomerStore.
func NewCustomerStore() *CustomerStore {
	return &CustomerStore{}
}

// --- Customer CRUD ---

// CreateCustomerParams holds the fields needed to create a customer.
type CreateCustomerParams struct {
	Email        string
	PasswordHash *string
	FirstName    string
	LastName     string
	Phone        *string
}

// Create inserts a new customer and returns it.
func (s *CustomerStore) Create(ctx context.Context, tx pgx.Tx, p CreateCustomerParams) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).CreateCustomer(ctx, sqlcgen.CreateCustomerParams{
		ID:           uuid.New(),
		Email:        p.Email,
		PasswordHash: p.PasswordHash,
		FirstName:    p.FirstName,
		LastName:     p.LastName,
		Phone:        p.Phone,
	})
	if err != nil {
		return nil, fmt.Errorf("insert customer: %w", err)
	}
	return customerFromRow(row), nil
}

// GetByID returns a customer by ID (staff-only, no ownership scoping).
func (s *CustomerStore) GetByID(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).GetCustomerByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get customer %s: %w", id, err)
	}
	return customerFromRow(row), nil
}

// DeadPaymentMethods is every card the bank has refused for good on this
// customer, oldest first. A renewal never charges one of them.
func (s *CustomerStore) DeadPaymentMethods(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) ([]string, error) {
	ids, err := sqlcgen.New(tx).ListDeadPaymentMethods(ctx, customerID)
	if err != nil {
		return nil, fmt.Errorf("list dead payment methods for %s: %w", customerID, err)
	}
	return ids, nil
}

// RecordDeadPaymentMethod adds a card the bank refused for good. Recording one
// already listed changes nothing, so two renewals that learn the same thing at
// once cannot lose either.
func (s *CustomerStore) RecordDeadPaymentMethod(ctx context.Context, tx pgx.Tx, customerID uuid.UUID, paymentMethodID, declineCode string) error {
	if err := sqlcgen.New(tx).RecordDeadPaymentMethod(ctx, sqlcgen.RecordDeadPaymentMethodParams{
		CustomerID:      customerID,
		PaymentMethodID: paymentMethodID,
		DeclineCode:     declineCode,
	}); err != nil {
		return fmt.Errorf("record dead payment method for %s: %w", customerID, err)
	}
	return nil
}

// GetByEmail returns a customer by email address (used for login).
func (s *CustomerStore) GetByEmail(ctx context.Context, tx pgx.Tx, email string) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).GetCustomerByEmail(ctx, email)
	if err != nil {
		return nil, fmt.Errorf("get customer by email: %w", err)
	}
	return customerFromRow(row), nil
}

// CustomerSort identifies how the list query should order results. Sorting is
// a closed enum rather than a column name so the HTTP layer can never reach a
// raw identifier into the ORDER BY.
type CustomerSort string

const (
	CustomerSortCreatedDesc CustomerSort = "created_desc"
	CustomerSortCreatedAsc  CustomerSort = "created_asc"
	CustomerSortNameAsc     CustomerSort = "name_asc"
	CustomerSortNameDesc    CustomerSort = "name_desc"
	CustomerSortEmailAsc    CustomerSort = "email_asc"
	CustomerSortEmailDesc   CustomerSort = "email_desc"
)

// CustomerFilter holds optional filters for listing customers.
type CustomerFilter struct {
	AccountType     *domain.AccountType
	WholesaleStatus *domain.WholesaleStatus
	EmailVerified   *bool
	// PriceListID scopes the list to the customers assigned to one price list —
	// the "who is on this list" question the price list detail page asks.
	PriceListID *uuid.UUID
	Search      string // ILIKE on name, email, or company name
	Sort        CustomerSort
	Limit       int
	Offset      int
}

// customerColumns is the select list shared by every query that scans into a
// domain.Customer via scanCustomers.
const customerColumns = `id, email, email_verified, password_hash, first_name, last_name, phone,
	                 tax_exempt, tax_exempt_reason, stripe_customer_id,
	                 price_list_id, account_type, wholesale_status, company_name,
	                 website, wholesale_notes, approved_at, approved_by,
	                 payment_terms_days, billing_method,
	                 two_fa_enabled, two_fa_method,
	                 preferred_local_fulfillment, order_reminders_enabled,
	                 metadata, created_at, updated_at`

// customerWhere grows query with the filter's WHERE clauses and returns the
// query, its args, and the next free placeholder number. List and
// CountCustomers must filter identically or the pagination totals lie, so both
// build their WHERE here rather than each keeping its own copy.
func customerWhere(query string, f CustomerFilter) (string, []any, int) {
	args := []any{}
	argN := 1

	if f.AccountType != nil {
		query += fmt.Sprintf(" AND account_type = $%d", argN)
		args = append(args, string(*f.AccountType))
		argN++
	}
	if f.WholesaleStatus != nil {
		query += fmt.Sprintf(" AND wholesale_status = $%d", argN)
		args = append(args, string(*f.WholesaleStatus))
		argN++
	}
	if f.EmailVerified != nil {
		query += fmt.Sprintf(" AND email_verified = $%d", argN)
		args = append(args, *f.EmailVerified)
		argN++
	}
	if f.PriceListID != nil {
		query += fmt.Sprintf(" AND price_list_id = $%d", argN)
		args = append(args, *f.PriceListID)
		argN++
	}
	if f.Search != "" {
		query += fmt.Sprintf(" AND (first_name || ' ' || last_name ILIKE $%d OR email ILIKE $%d OR coalesce(company_name, '') ILIKE $%d)", argN, argN, argN)
		args = append(args, "%"+f.Search+"%")
		argN++
	}

	return query, args, argN
}

// customerOrderBy maps the sort enum to SQL. Name sorts run on last name first
// because staff scan the list the way they'd scan a rolodex. The default
// matches the historical behaviour: newest signups on top.
func customerOrderBy(sort CustomerSort) string {
	switch sort {
	case CustomerSortCreatedAsc:
		return " ORDER BY created_at ASC"
	case CustomerSortNameAsc:
		return " ORDER BY last_name ASC, first_name ASC"
	case CustomerSortNameDesc:
		return " ORDER BY last_name DESC, first_name DESC"
	case CustomerSortEmailAsc:
		return " ORDER BY email ASC"
	case CustomerSortEmailDesc:
		return " ORDER BY email DESC"
	default:
		return " ORDER BY created_at DESC"
	}
}

// List returns customers matching the given filter (staff-only).
// This method is hand-written because sqlc cannot generate dynamic WHERE clauses.
func (s *CustomerStore) List(ctx context.Context, tx pgx.Tx, f CustomerFilter) ([]domain.Customer, error) {
	query, args, argN := customerWhere(`SELECT `+customerColumns+` FROM customers WHERE true`, f)

	query += customerOrderBy(f.Sort)

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	query += fmt.Sprintf(" LIMIT $%d", argN)
	args = append(args, limit)
	argN++

	if f.Offset > 0 {
		query += fmt.Sprintf(" OFFSET $%d", argN)
		args = append(args, f.Offset)
	}

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list customers: %w", err)
	}
	defer rows.Close()

	return scanCustomers(rows)
}

// scanCustomers drains rows selected with customerColumns into domain values.
func scanCustomers(rows pgx.Rows) ([]domain.Customer, error) {
	var customers []domain.Customer
	for rows.Next() {
		var c domain.Customer
		var accountType string
		var wholesaleStatus *string
		var billingMethod string
		var paymentTermsDays *int32
		var preferredLocal *string
		var metadata []byte
		var approvedAt pgtype.Timestamptz
		if err := rows.Scan(
			&c.ID, &c.Email, &c.EmailVerified, &c.PasswordHash, &c.FirstName, &c.LastName, &c.Phone,
			&c.TaxExempt, &c.TaxExemptReason, &c.StripeCustomerID,
			&c.PriceListID, &accountType, &wholesaleStatus, &c.CompanyName,
			&c.Website, &c.WholesaleNotes, &approvedAt, &c.ApprovedBy,
			&paymentTermsDays, &billingMethod,
			&c.TwoFAEnabled, &c.TwoFAMethod,
			&preferredLocal, &c.OrderRemindersEnabled,
			&metadata, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan customer: %w", err)
		}
		c.AccountType = domain.AccountType(accountType)
		c.BillingMethod = domain.BillingMethod(billingMethod)
		if paymentTermsDays != nil {
			v := int(*paymentTermsDays)
			c.PaymentTermsDays = &v
		}
		if wholesaleStatus != nil {
			ws := domain.WholesaleStatus(*wholesaleStatus)
			c.WholesaleStatus = &ws
		}
		if preferredLocal != nil {
			m := domain.ShippingMethod(*preferredLocal)
			c.PreferredLocalFulfillment = &m
		}
		c.ApprovedAt = timestampFromPG(approvedAt)
		c.Metadata = metadataFromJSON(metadata)
		customers = append(customers, c)
	}
	return customers, rows.Err()
}

// CountCustomers returns the number of customers matching the given filter.
func (s *CustomerStore) CountCustomers(ctx context.Context, tx pgx.Tx, f CustomerFilter) (int, error) {
	query, args, _ := customerWhere(`SELECT COUNT(*) FROM customers WHERE true`, f)

	var count int
	if err := tx.QueryRow(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count customers: %w", err)
	}
	return count, nil
}

// SuggestCustomers returns customers whose name, email, or company is a fuzzy
// (trigram) match for term, best match first.
//
// This backs the "did you mean" fallback on the admin list when an exact search
// returns nothing, so it deliberately ignores the caller's other filters: the
// operator has already found nothing where they were looking, and the useful
// answer is "here's who you probably meant" wherever that account lives. The
// `%` operator uses pg_trgm's similarity threshold (0.3 by default), so a term
// with no near match returns an empty slice rather than noise.
func (s *CustomerStore) SuggestCustomers(ctx context.Context, tx pgx.Tx, term string, limit int) ([]domain.Customer, error) {
	if term == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}

	// The score is computed in a subquery so the outer select list stays
	// exactly customerColumns and scanCustomers can be reused.
	query := `SELECT ` + customerColumns + ` FROM (
	              SELECT *, GREATEST(
	                  similarity(first_name || ' ' || last_name, $1),
	                  similarity(email, $1),
	                  similarity(coalesce(company_name, ''), $1)
	              ) AS match_score
	              FROM customers
	              WHERE (first_name || ' ' || last_name) % $1
	                 OR email % $1
	                 OR coalesce(company_name, '') % $1
	          ) matches
	          ORDER BY match_score DESC, last_name ASC
	          LIMIT $2`

	rows, err := tx.Query(ctx, query, term, limit)
	if err != nil {
		return nil, fmt.Errorf("suggest customers: %w", err)
	}
	defer rows.Close()

	return scanCustomers(rows)
}

// UpdateName sets a customer's first and last name.
func (s *CustomerStore) UpdateName(ctx context.Context, tx pgx.Tx, id uuid.UUID, firstName, lastName string) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).UpdateCustomerName(ctx, sqlcgen.UpdateCustomerNameParams{
		ID:        id,
		FirstName: firstName,
		LastName:  lastName,
	})
	if err != nil {
		return nil, fmt.Errorf("update customer name: %w", err)
	}
	return customerFromRow(row), nil
}

// UpdateEmail sets a customer's email and resets email_verified to false.
func (s *CustomerStore) UpdateEmail(ctx context.Context, tx pgx.Tx, id uuid.UUID, email string) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).UpdateCustomerEmail(ctx, sqlcgen.UpdateCustomerEmailParams{
		ID:    id,
		Email: email,
	})
	if err != nil {
		return nil, fmt.Errorf("update customer email: %w", err)
	}
	return customerFromRow(row), nil
}

// UpdatePhone sets a customer's phone. Pass nil to clear it.
func (s *CustomerStore) UpdatePhone(ctx context.Context, tx pgx.Tx, id uuid.UUID, phone *string) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).UpdateCustomerPhone(ctx, sqlcgen.UpdateCustomerPhoneParams{
		ID:    id,
		Phone: phone,
	})
	if err != nil {
		return nil, fmt.Errorf("update customer phone: %w", err)
	}
	return customerFromRow(row), nil
}

// UpdatePassword sets a customer's password hash.
func (s *CustomerStore) UpdatePassword(ctx context.Context, tx pgx.Tx, id uuid.UUID, hash string) error {
	err := sqlcgen.New(tx).UpdateCustomerPassword(ctx, sqlcgen.UpdateCustomerPasswordParams{
		ID:           id,
		PasswordHash: &hash,
	})
	if err != nil {
		return fmt.Errorf("update customer password: %w", err)
	}
	return nil
}

// UpdateEmailVerified marks a customer's email as verified.
func (s *CustomerStore) UpdateEmailVerified(ctx context.Context, tx pgx.Tx, id uuid.UUID, verified bool) error {
	err := sqlcgen.New(tx).UpdateCustomerEmailVerified(ctx, sqlcgen.UpdateCustomerEmailVerifiedParams{
		ID:            id,
		EmailVerified: verified,
	})
	if err != nil {
		return fmt.Errorf("update customer email_verified: %w", err)
	}
	return nil
}

// UpdateTaxExempt sets a customer's tax exemption status.
func (s *CustomerStore) UpdateTaxExempt(ctx context.Context, tx pgx.Tx, id uuid.UUID, exempt bool, reason *string) error {
	err := sqlcgen.New(tx).UpdateCustomerTaxExempt(ctx, sqlcgen.UpdateCustomerTaxExemptParams{
		ID:              id,
		TaxExempt:       exempt,
		TaxExemptReason: reason,
	})
	if err != nil {
		return fmt.Errorf("update customer tax_exempt: %w", err)
	}
	return nil
}

// UpdatePriceList sets a customer's assigned price list. Pass nil to clear it.
func (s *CustomerStore) UpdatePriceList(ctx context.Context, tx pgx.Tx, id uuid.UUID, priceListID *uuid.UUID) error {
	err := sqlcgen.New(tx).UpdateCustomerPriceList(ctx, sqlcgen.UpdateCustomerPriceListParams{
		ID:          id,
		PriceListID: priceListID,
	})
	if err != nil {
		return fmt.Errorf("update customer price list: %w", err)
	}
	return nil
}

// UpdateStripeCustomerID sets the Stripe customer ID on a customer.
func (s *CustomerStore) UpdateStripeCustomerID(ctx context.Context, tx pgx.Tx, id uuid.UUID, stripeID string) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).UpdateCustomerStripeCustomerID(ctx, sqlcgen.UpdateCustomerStripeCustomerIDParams{
		ID:               id,
		StripeCustomerID: &stripeID,
	})
	if err != nil {
		return nil, fmt.Errorf("update customer stripe customer id: %w", err)
	}
	return customerFromRow(row), nil
}

// GetByStripeCustomerID returns a customer by their Stripe customer ID.
func (s *CustomerStore) GetByStripeCustomerID(ctx context.Context, tx pgx.Tx, stripeID string) (*domain.Customer, error) {
	row, err := sqlcgen.New(tx).GetCustomerByStripeCustomerID(ctx, &stripeID)
	if err != nil {
		return nil, fmt.Errorf("get customer by stripe customer id: %w", err)
	}
	return customerFromRow(row), nil
}

// Delete hard-deletes a customer by ID.
func (s *CustomerStore) Delete(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := sqlcgen.New(tx).DeleteCustomer(ctx, id); err != nil {
		return fmt.Errorf("delete customer: %w", err)
	}
	return nil
}

// --- Address CRUD ---
//
// These methods store and return address fields byte-for-byte. Canonicalization
// -- USPS state codes, ZIP+4 truncation -- belongs to CustomerService and must
// NOT be duplicated here as an upper(), a regexp_replace, a trigger or a
// generated column. Keeping the store literal is what makes the service's
// guarantee verifiable: if normalization also happened in SQL, a bug in the
// service layer would be invisible to every test that reads a row back.
//
// Nor do these filter or deduplicate. Two rows the service considers the same
// destination are still two rows here.

// CreateAddressParams holds the fields needed to create an address.
type CreateAddressParams struct {
	CustomerID  *uuid.UUID
	FirstName   string
	LastName    string
	Company     *string
	Line1       string
	Line2       *string
	City        string
	State       string
	PostalCode  string
	CountryCode string
	IsDefault   bool
}

// CreateAddress inserts a new address.
func (s *CustomerStore) CreateAddress(ctx context.Context, tx pgx.Tx, p CreateAddressParams) (*domain.Address, error) {
	row, err := sqlcgen.New(tx).CreateAddress(ctx, sqlcgen.CreateAddressParams{
		ID:          uuid.New(),
		CustomerID:  p.CustomerID,
		FirstName:   p.FirstName,
		LastName:    p.LastName,
		Company:     p.Company,
		Line1:       p.Line1,
		Line2:       p.Line2,
		City:        p.City,
		State:       p.State,
		PostalCode:  p.PostalCode,
		CountryCode: p.CountryCode,
		IsDefault:   p.IsDefault,
	})
	if err != nil {
		return nil, fmt.Errorf("insert address: %w", err)
	}
	return addressFromRow(row), nil
}

// GetAddress returns an address by ID, scoped to a customer (storefront).
func (s *CustomerStore) GetAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID) (*domain.Address, error) {
	row, err := sqlcgen.New(tx).GetAddress(ctx, sqlcgen.GetAddressParams{
		ID:         id,
		CustomerID: &customerID,
	})
	if err != nil {
		return nil, fmt.Errorf("get address %s: %w", id, err)
	}
	return addressFromRow(row), nil
}

// GetAddressByIDAsStaff returns an address by ID (staff-only, no ownership scoping).
func (s *CustomerStore) GetAddressByIDAsStaff(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.Address, error) {
	row, err := sqlcgen.New(tx).GetAddressByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get address %s: %w", id, err)
	}
	return addressFromRow(row), nil
}

// ListAddresses returns all addresses for a customer.
func (s *CustomerStore) ListAddresses(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) ([]domain.Address, error) {
	rows, err := sqlcgen.New(tx).ListAddresses(ctx, &customerID)
	if err != nil {
		return nil, fmt.Errorf("list addresses: %w", err)
	}
	addresses := make([]domain.Address, len(rows))
	for i, r := range rows {
		addresses[i] = *addressFromRow(r)
	}
	return addresses, nil
}

// UpdateAddress updates an address's fields, scoped to a customer.
func (s *CustomerStore) UpdateAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID, p CreateAddressParams) (*domain.Address, error) {
	row, err := sqlcgen.New(tx).UpdateAddress(ctx, sqlcgen.UpdateAddressParams{
		ID:          id,
		CustomerID:  &customerID,
		FirstName:   p.FirstName,
		LastName:    p.LastName,
		Company:     p.Company,
		Line1:       p.Line1,
		Line2:       p.Line2,
		City:        p.City,
		State:       p.State,
		PostalCode:  p.PostalCode,
		CountryCode: p.CountryCode,
	})
	if err != nil {
		return nil, fmt.Errorf("update address: %w", err)
	}
	return addressFromRow(row), nil
}

// SetDefaultAddress sets an address as the default, clearing others.
func (s *CustomerStore) SetDefaultAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID) error {
	q := sqlcgen.New(tx)
	if err := q.ClearDefaultAddresses(ctx, &customerID); err != nil {
		return fmt.Errorf("clear default addresses: %w", err)
	}
	if err := q.SetDefaultAddress(ctx, sqlcgen.SetDefaultAddressParams{
		ID:         id,
		CustomerID: &customerID,
	}); err != nil {
		return fmt.Errorf("set default address: %w", err)
	}
	return nil
}

// CountAddresses returns the number of addresses for a customer.
func (s *CustomerStore) CountAddresses(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) (int, error) {
	count, err := sqlcgen.New(tx).CountAddresses(ctx, &customerID)
	if err != nil {
		return 0, fmt.Errorf("count addresses: %w", err)
	}
	return int(count), nil
}

// DeleteAddress removes an address, scoped to a customer. One that an order,
// cart or subscription still points at cannot be deleted, so it is hidden
// instead: the customer-scoped reads stop returning it, and
// GetAddressByIDAsStaff still does.
//
// The delete runs in a savepoint because a foreign key error would otherwise
// abort the caller's transaction. Letting the constraint decide means a new
// table that references addresses is covered without a change here.
func (s *CustomerStore) DeleteAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID) error {
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		return sqlcgen.New(sp).DeleteAddress(ctx, sqlcgen.DeleteAddressParams{ID: id, CustomerID: &customerID})
	})
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgForeignKeyViolation {
		return fmt.Errorf("delete address: %w", err)
	}
	if err := sqlcgen.New(tx).HideAddress(ctx, sqlcgen.HideAddressParams{ID: id, CustomerID: &customerID}); err != nil {
		return fmt.Errorf("hide address: %w", err)
	}
	return nil
}

// CountLiveSubscriptionsAtAddress counts a customer's subscriptions that will
// still renew to an address.
func (s *CustomerStore) CountLiveSubscriptionsAtAddress(ctx context.Context, tx pgx.Tx, id, customerID uuid.UUID) (int, error) {
	n, err := sqlcgen.New(tx).CountLiveSubscriptionsAtAddress(ctx, sqlcgen.CountLiveSubscriptionsAtAddressParams{
		CustomerID: customerID, ShippingAddressID: id,
	})
	if err != nil {
		return 0, fmt.Errorf("count live subscriptions at address: %w", err)
	}
	return int(n), nil
}

// UpdatePaymentTerms sets a customer's payment terms in days.
func (s *CustomerStore) UpdatePaymentTerms(ctx context.Context, tx pgx.Tx, id uuid.UUID, days *int) error {
	var dbDays *int32
	if days != nil {
		v := int32(*days)
		dbDays = &v
	}
	err := sqlcgen.New(tx).UpdateCustomerPaymentTerms(ctx, sqlcgen.UpdateCustomerPaymentTermsParams{
		ID:               id,
		PaymentTermsDays: dbDays,
	})
	if err != nil {
		return fmt.Errorf("update customer payment terms: %w", err)
	}
	return nil
}

// UpdatePreferredLocalFulfillment sets a customer's saved fulfillment choice.
// Pass nil to clear the preference (back to "ask each time"). The DB CHECK
// constraint enforces the value is pickup, local_delivery, or shipped.
func (s *CustomerStore) UpdatePreferredLocalFulfillment(ctx context.Context, tx pgx.Tx, id uuid.UUID, method *domain.ShippingMethod) error {
	var v *string
	if method != nil {
		s := string(*method)
		v = &s
	}
	err := sqlcgen.New(tx).UpdateCustomerPreferredLocalFulfillment(ctx, sqlcgen.UpdateCustomerPreferredLocalFulfillmentParams{
		ID:                        id,
		PreferredLocalFulfillment: v,
	})
	if err != nil {
		return fmt.Errorf("update customer preferred local fulfillment: %w", err)
	}
	return nil
}

// UpdateBillingMethod sets a customer's billing method.
func (s *CustomerStore) UpdateBillingMethod(ctx context.Context, tx pgx.Tx, id uuid.UUID, method domain.BillingMethod) error {
	err := sqlcgen.New(tx).UpdateCustomerBillingMethod(ctx, sqlcgen.UpdateCustomerBillingMethodParams{
		ID:            id,
		BillingMethod: string(method),
	})
	if err != nil {
		return fmt.Errorf("update customer billing method: %w", err)
	}
	return nil
}

// --- QuickBooks sync methods ---

// SetQBCustomerID sets the QB customer ID on a customer.
func (s *CustomerStore) SetQBCustomerID(ctx context.Context, tx pgx.Tx, id uuid.UUID, qbID string) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers SET qb_customer_id = $2, qb_synced_at = now(), updated_at = now() WHERE id = $1`,
		id, qbID,
	)
	if err != nil {
		return fmt.Errorf("set qb customer id: %w", err)
	}
	return nil
}

// SetQBSyncedAt updates the QB sync timestamp on a customer.
func (s *CustomerStore) SetQBSyncedAt(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers SET qb_synced_at = now(), updated_at = now() WHERE id = $1`,
		id,
	)
	if err != nil {
		return fmt.Errorf("set qb synced at: %w", err)
	}
	return nil
}

// --- Wholesale state transitions ---

// SetWholesaleApplicationFields promotes a standard customer to a pending
// wholesale applicant and records the company details submitted with the application.
func (s *CustomerStore) SetWholesaleApplicationFields(ctx context.Context, tx pgx.Tx, id uuid.UUID, companyName string, website *string) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers
		 SET account_type = 'wholesale', wholesale_status = 'pending',
		     company_name = $2, website = $3, updated_at = now()
		 WHERE id = $1`,
		id, companyName, website,
	)
	if err != nil {
		return fmt.Errorf("set wholesale application fields: %w", err)
	}
	return nil
}

// SetWholesaleApproved transitions a pending wholesale applicant to approved
// and records who approved them and when.
func (s *CustomerStore) SetWholesaleApproved(ctx context.Context, tx pgx.Tx, id uuid.UUID, approvedBy *uuid.UUID, approvedAt time.Time) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers
		 SET wholesale_status = 'approved', approved_at = $2, approved_by = $3, updated_at = now()
		 WHERE id = $1`,
		id, approvedAt, approvedBy,
	)
	if err != nil {
		return fmt.Errorf("set wholesale approved: %w", err)
	}
	return nil
}

// SetWholesaleNotes updates the wholesale notes field (used for decline reasons or staff commentary).
func (s *CustomerStore) SetWholesaleNotes(ctx context.Context, tx pgx.Tx, id uuid.UUID, notes string) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers SET wholesale_notes = $2, updated_at = now() WHERE id = $1`,
		id, notes,
	)
	if err != nil {
		return fmt.Errorf("set wholesale notes: %w", err)
	}
	return nil
}

// SetWholesaleDeclined moves a pending application to the declined state and
// records the decline reason in wholesale_notes.
func (s *CustomerStore) SetWholesaleDeclined(ctx context.Context, tx pgx.Tx, id uuid.UUID, notes string) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers
		 SET wholesale_status = 'declined', wholesale_notes = $2, updated_at = now()
		 WHERE id = $1`,
		id, notes,
	)
	if err != nil {
		return fmt.Errorf("set wholesale declined: %w", err)
	}
	return nil
}

// SetWholesaleSuspended suspends an approved wholesale account and records
// the reason in wholesale_notes.
func (s *CustomerStore) SetWholesaleSuspended(ctx context.Context, tx pgx.Tx, id uuid.UUID, notes string) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers
		 SET wholesale_status = 'suspended', wholesale_notes = $2, updated_at = now()
		 WHERE id = $1`,
		id, notes,
	)
	if err != nil {
		return fmt.Errorf("set wholesale suspended: %w", err)
	}
	return nil
}

// SetWholesaleReactivated reactivates a suspended wholesale account and clears
// the suspension notes.
func (s *CustomerStore) SetWholesaleReactivated(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx,
		`UPDATE customers
		 SET wholesale_status = 'approved', wholesale_notes = NULL, updated_at = now()
		 WHERE id = $1`,
		id,
	)
	if err != nil {
		return fmt.Errorf("set wholesale reactivated: %w", err)
	}
	return nil
}

// ListWholesaleWithQBCustomerID returns all wholesale customers that have a QB customer ID.
// Used for the "Re-sync all customers" admin action.
func (s *CustomerStore) ListWholesaleWithQBCustomerID(ctx context.Context, tx pgx.Tx) ([]domain.Customer, error) {
	rows, err := tx.Query(ctx,
		`SELECT id, email, email_verified, password_hash, first_name, last_name, phone,
		        tax_exempt, tax_exempt_reason, stripe_customer_id,
		        price_list_id, account_type, wholesale_status, company_name,
		        website, wholesale_notes, approved_at, approved_by,
		        payment_terms_days, billing_method,
		        qb_customer_id, qb_synced_at,
		        two_fa_enabled, two_fa_method,
		        preferred_local_fulfillment, order_reminders_enabled,
		        metadata, created_at, updated_at
		 FROM customers
		 WHERE account_type = 'wholesale' AND qb_customer_id IS NOT NULL
		 ORDER BY company_name`)
	if err != nil {
		return nil, fmt.Errorf("list wholesale with qb id: %w", err)
	}
	defer rows.Close()

	var customers []domain.Customer
	for rows.Next() {
		var c domain.Customer
		var accountType string
		var wholesaleStatus *string
		var billingMethod string
		var paymentTermsDays *int32
		var preferredLocal *string
		var metadata []byte
		var approvedAt pgtype.Timestamptz
		var qbSyncedAt pgtype.Timestamptz
		if err := rows.Scan(
			&c.ID, &c.Email, &c.EmailVerified, &c.PasswordHash, &c.FirstName, &c.LastName, &c.Phone,
			&c.TaxExempt, &c.TaxExemptReason, &c.StripeCustomerID,
			&c.PriceListID, &accountType, &wholesaleStatus, &c.CompanyName,
			&c.Website, &c.WholesaleNotes, &approvedAt, &c.ApprovedBy,
			&paymentTermsDays, &billingMethod,
			&c.QBCustomerID, &qbSyncedAt,
			&c.TwoFAEnabled, &c.TwoFAMethod,
			&preferredLocal, &c.OrderRemindersEnabled,
			&metadata, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan wholesale customer: %w", err)
		}
		c.AccountType = domain.AccountType(accountType)
		c.BillingMethod = domain.BillingMethod(billingMethod)
		if paymentTermsDays != nil {
			v := int(*paymentTermsDays)
			c.PaymentTermsDays = &v
		}
		if wholesaleStatus != nil {
			ws := domain.WholesaleStatus(*wholesaleStatus)
			c.WholesaleStatus = &ws
		}
		if preferredLocal != nil {
			m := domain.ShippingMethod(*preferredLocal)
			c.PreferredLocalFulfillment = &m
		}
		c.ApprovedAt = timestampFromPG(approvedAt)
		c.QBSyncedAt = timestampFromPG(qbSyncedAt)
		c.Metadata = metadataFromJSON(metadata)
		customers = append(customers, c)
	}
	return customers, rows.Err()
}

// UpdateOrderRemindersEnabled sets whether the customer receives the weekly
// wholesale order reminder.
func (s *CustomerStore) UpdateOrderRemindersEnabled(ctx context.Context, tx pgx.Tx, id uuid.UUID, enabled bool) error {
	q := sqlcgen.New(tx)
	if err := q.UpdateCustomerOrderRemindersEnabled(ctx, sqlcgen.UpdateCustomerOrderRemindersEnabledParams{
		ID:                    id,
		OrderRemindersEnabled: enabled,
	}); err != nil {
		return fmt.Errorf("update order reminders enabled: %w", err)
	}
	return nil
}

// ListOrderReminderRecipients returns approved wholesale customers who placed
// at least one order in the trailing `since` window, have not ordered again
// since `suppressSince`, and have reminders enabled.
//
// Cancelled and refunded orders do not count as activity — an account whose
// only recent order was cancelled has not actually been buying, and reminding
// them to "order again" would be wrong. The window is measured against
// placed_at (when the customer ordered), never created_at, so backfilled and
// imported orders sort by real-world order date.
//
// suppressSince is what stops the reminder nagging someone who already
// ordered this cycle. It applies to the *most recent* order (HAVING on the
// aggregate), not to individual rows: a customer who ordered three weeks ago
// and again on Wednesday is suppressed, because their latest order already
// covers this week. Callers pass the reminder interval, so the rule reads as
// "skip anyone who has ordered since the last time we asked".
func (s *CustomerStore) ListOrderReminderRecipients(ctx context.Context, tx pgx.Tx, since, suppressSince time.Time) ([]domain.OrderReminderRecipient, error) {
	rows, err := tx.Query(ctx,
		`SELECT c.id, c.email, c.company_name, c.first_name, c.last_name,
		        max(o.placed_at) AS last_order_at
		 FROM customers c
		 JOIN orders o ON o.customer_id = c.id
		 WHERE c.account_type = 'wholesale'
		   AND c.wholesale_status = 'approved'
		   AND c.order_reminders_enabled
		   AND o.channel = 'wholesale'
		   AND o.status NOT IN ('cancelled', 'refunded')
		   AND o.placed_at >= $1
		 GROUP BY c.id, c.email, c.company_name, c.first_name, c.last_name
		 HAVING max(o.placed_at) < $2
		 ORDER BY c.company_name NULLS LAST, c.email`, since, suppressSince)
	if err != nil {
		return nil, fmt.Errorf("list order reminder recipients: %w", err)
	}
	defer rows.Close()

	recipients := []domain.OrderReminderRecipient{}
	for rows.Next() {
		var r domain.OrderReminderRecipient
		if err := rows.Scan(&r.CustomerID, &r.Email, &r.CompanyName,
			&r.FirstName, &r.LastName, &r.LastOrderAt); err != nil {
			return nil, fmt.Errorf("scan order reminder recipient: %w", err)
		}
		recipients = append(recipients, r)
	}
	return recipients, rows.Err()
}

// --- Row converters ---

func customerFromRow(r sqlcgen.Customer) *domain.Customer {
	c := &domain.Customer{
		ID:                    r.ID,
		Email:                 r.Email,
		EmailVerified:         r.EmailVerified,
		PasswordHash:          r.PasswordHash,
		FirstName:             r.FirstName,
		LastName:              r.LastName,
		Phone:                 r.Phone,
		TaxExempt:             r.TaxExempt,
		TaxExemptReason:       r.TaxExemptReason,
		StripeCustomerID:      r.StripeCustomerID,
		PriceListID:           r.PriceListID,
		AccountType:           domain.AccountType(r.AccountType),
		CompanyName:           r.CompanyName,
		Website:               r.Website,
		WholesaleNotes:        r.WholesaleNotes,
		ApprovedAt:            timestampFromPG(r.ApprovedAt),
		ApprovedBy:            r.ApprovedBy,
		BillingMethod:         domain.BillingMethod(r.BillingMethod),
		TwoFAEnabled:          r.TwoFaEnabled,
		TwoFAMethod:           r.TwoFaMethod,
		OrderRemindersEnabled: r.OrderRemindersEnabled,
		Metadata:              metadataFromJSON(r.Metadata),
		CreatedAt:             r.CreatedAt,
		UpdatedAt:             r.UpdatedAt,
		// The query has always selected these two; the mapper dropped them, so
		// every customer read this way came back looking unlinked from
		// QuickBooks no matter what the column said. That made
		// EnsureQBCustomer take find-or-create on every run — its
		// sync-if-changed branch was unreachable — and made SyncQBPayment
		// return early every time, so payments recorded against a QB invoice
		// were never sent back to QuickBooks at all.
		QBCustomerID: r.QbCustomerID,
		QBSyncedAt:   timestampFromPG(r.QbSyncedAt),
	}
	if r.PaymentTermsDays != nil {
		v := int(*r.PaymentTermsDays)
		c.PaymentTermsDays = &v
	}
	if r.WholesaleStatus != nil {
		ws := domain.WholesaleStatus(*r.WholesaleStatus)
		c.WholesaleStatus = &ws
	}
	if r.PreferredLocalFulfillment != nil {
		m := domain.ShippingMethod(*r.PreferredLocalFulfillment)
		c.PreferredLocalFulfillment = &m
	}
	return c
}

func addressFromRow(r sqlcgen.Address) *domain.Address {
	return &domain.Address{
		ID:          r.ID,
		CustomerID:  r.CustomerID,
		FirstName:   r.FirstName,
		LastName:    r.LastName,
		Company:     r.Company,
		Line1:       r.Line1,
		Line2:       r.Line2,
		City:        r.City,
		State:       r.State,
		PostalCode:  r.PostalCode,
		CountryCode: r.CountryCode,
		IsDefault:   r.IsDefault,
	}
}

// GetAnnouncementsEnabled reports whether the customer's account contact
// receives staff announcements.
//
// Read on its own rather than carried on domain.Customer: the flag is needed on
// exactly one screen (the customer detail toggle) and in the audience query,
// and threading it through the generated customer row would touch every read
// path in the codebase to serve those two.
func (s *CustomerStore) GetAnnouncementsEnabled(ctx context.Context, tx pgx.Tx, id uuid.UUID) (bool, error) {
	var enabled bool
	if err := tx.QueryRow(ctx,
		`SELECT announcements_enabled FROM customers WHERE id = $1`, id).Scan(&enabled); err != nil {
		return false, fmt.Errorf("get announcements enabled: %w", err)
	}
	return enabled, nil
}

// UpdateAnnouncementsEnabled sets whether the customer receives staff
// announcements. Separate from UpdateOrderRemindersEnabled on purpose — see
// migration 071 for why the two subscriptions do not share a flag.
func (s *CustomerStore) UpdateAnnouncementsEnabled(ctx context.Context, tx pgx.Tx, id uuid.UUID, enabled bool) error {
	if _, err := tx.Exec(ctx,
		`UPDATE customers SET announcements_enabled = $2, updated_at = now() WHERE id = $1`,
		id, enabled); err != nil {
		return fmt.Errorf("update announcements enabled: %w", err)
	}
	return nil
}
