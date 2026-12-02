package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/admin"
	"github.com/dukerupert/hiri/internal/ui/components/toast"
)

func (d *Deps) handleAdminDiscountList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	activeFilter := r.URL.Query().Get("active")
	pageStr := r.URL.Query().Get("page")

	page := 1
	if p, err := strconv.Atoi(pageStr); err == nil && p > 0 {
		page = p
	}

	perPage := 25
	filter := store.DiscountFilter{
		Limit:  perPage + 1,
		Offset: (page - 1) * perPage,
	}

	if activeFilter != "" {
		active := activeFilter == "true"
		filter.Active = &active
	}

	var discounts []domain.Discount
	var hasMore bool
	codes := map[uuid.UUID][]domain.CouponCode{}
	redemptions := map[uuid.UUID]int{}

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		discounts, txErr = d.DiscountService.ListDiscounts(ctx, tx, filter)
		if txErr != nil {
			return txErr
		}
		hasMore = len(discounts) > perPage
		if hasMore {
			discounts = discounts[:perPage]
		}
		for _, disc := range discounts {
			cc, ccErr := d.DiscountService.ListCouponCodes(ctx, tx, disc.ID)
			if ccErr != nil {
				return ccErr
			}
			codes[disc.ID] = cc
			if disc.UsageLimit == domain.CouponUsageOncePerCustomer {
				n, nErr := d.DiscountService.CountRedemptions(ctx, tx, disc.ID)
				if nErr != nil {
					return nErr
				}
				redemptions[disc.ID] = n
			}
		}
		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	name, role := staffNameRole(r)
	props := admin.DiscountListProps{
		Discounts:    discounts,
		Codes:        codes,
		Redemptions:  redemptions,
		ActiveFilter: activeFilter,
		Page:         page,
		PerPage:      perPage,
		HasMore:      hasMore,
		MerchantTZ:   d.MerchantTZ,
		StaffName:    name,
		StaffRole:    role,
	}

	if IsHTMX(r) {
		admin.DiscountListContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	admin.DiscountList(props).Render(ctx, w) //nolint:errcheck
}

func renderDiscountError(w http.ResponseWriter, r *http.Request, msg string) {
	if IsHTMX(r) {
		// Toast only — nothing else is rendered, so the main swap must be
		// cancelled or the empty remainder would blank the swap target.
		w.Header().Set("HX-Reswap", "none")
		w.WriteHeader(http.StatusOK)
		toast.Toast(toast.VariantError, msg).Render(r.Context(), w) //nolint:errcheck
		return
	}
	http.Error(w, msg, http.StatusBadRequest)
}

// handleAdminDiscountCreate creates a discount with its coupon code.
func (d *Deps) handleAdminDiscountCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if err := r.ParseForm(); err != nil {
		Error(w, r, err)
		return
	}

	name := r.FormValue("name")
	code := r.FormValue("code")
	discountType := domain.DiscountType(r.FormValue("type"))
	if name == "" || code == "" {
		renderDiscountError(w, r, "Name and code are required.")
		return
	}

	var value int
	switch discountType {
	case domain.DiscountTypePercentage:
		v, err := strconv.Atoi(r.FormValue("value"))
		if err != nil || v < 1 || v > 100 {
			renderDiscountError(w, r, "Percentage must be 1-100.")
			return
		}
		value = v
	case domain.DiscountTypeFixedAmount:
		cents, ok := parseDollars(r.FormValue("value"))
		if !ok || cents < 1 {
			renderDiscountError(w, r, "Amount must be a positive dollar value.")
			return
		}
		value = cents
	default:
		renderDiscountError(w, r, "Pick a discount type.")
		return
	}

	var minimumOrderCents *int
	if raw := r.FormValue("minimum_order"); raw != "" {
		cents, ok := parseDollars(raw)
		if !ok {
			renderDiscountError(w, r, "Minimum order must be a dollar value.")
			return
		}
		if cents > 0 {
			minimumOrderCents = &cents
		}
	}

	maxDiscountCents, ok := parseDiscountCap(r.FormValue("max_discount"))
	if !ok {
		renderDiscountError(w, r, "Most off per order must be a dollar value.")
		return
	}

	usageLimit := domain.CouponUsageLimit(r.FormValue("usage_limit"))
	if usageLimit == "" {
		usageLimit = domain.CouponUsageSingleUse
	}
	if !usageLimit.Valid() {
		renderDiscountError(w, r, "Pick how often the code can be used.")
		return
	}
	eligibility := domain.DiscountEligibility(r.FormValue("eligibility"))
	if eligibility == "" {
		eligibility = domain.DiscountEligibilityAnyone
	}
	if !eligibility.Valid() {
		renderDiscountError(w, r, "Pick who can use the code.")
		return
	}
	appliesTo := domain.DiscountAppliesTo(r.FormValue("applies_to"))
	if appliesTo == "" {
		appliesTo = domain.DiscountAppliesToOneTime
	}
	if !appliesTo.Valid() {
		renderDiscountError(w, r, "Pick which orders the code works on.")
		return
	}

	var expiresAt *time.Time
	if raw := r.FormValue("expires_at"); raw != "" {
		day, err := time.ParseInLocation("2006-01-02", raw, d.MerchantTZ)
		if err != nil {
			renderDiscountError(w, r, "Expiration date must be a valid date.")
			return
		}
		// The code works through the end of the chosen day, merchant time.
		end := day.AddDate(0, 0, 1)
		expiresAt = &end
	}

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.DiscountService.CreateWithCode(ctx, tx, app.CreateDiscountParams{
			Name:              name,
			Type:              discountType,
			Value:             value,
			MinimumOrderCents: minimumOrderCents,
			ExpiresAt:         expiresAt,
			Code:              code,
			UsageLimit:        usageLimit,
			Eligibility:       eligibility,
			AppliesTo:         appliesTo,
			MaxDiscountCents:  maxDiscountCents,
			FreeShipping:      r.FormValue("free_shipping") == "on",
		}, staffActor(r))
		return txErr
	})
	if err != nil {
		switch {
		case errors.Is(err, app.ErrCouponCodeExists):
			renderDiscountError(w, r, "That coupon code is already in use.")
		case errors.Is(err, app.ErrDiscountInvalid):
			renderDiscountError(w, r, "Discount fields are invalid.")
		default:
			Error(w, r, err)
		}
		return
	}

	http.Redirect(w, r, "/admin/discounts", http.StatusSeeOther)
}

// handleAdminDiscountDeactivate turns a discount off.
func (d *Deps) handleAdminDiscountDeactivate(w http.ResponseWriter, r *http.Request) {
	d.setDiscountActive(w, r, false)
}

// handleAdminDiscountActivate turns a discount back on.
func (d *Deps) handleAdminDiscountActivate(w http.ResponseWriter, r *http.Request) {
	d.setDiscountActive(w, r, true)
}

func (d *Deps) setDiscountActive(w http.ResponseWriter, r *http.Request, active bool) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.DiscountService.SetActive(ctx, tx, id, active, staffActor(r))
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	http.Redirect(w, r, discountReturnPath(r, id), http.StatusSeeOther)
}

// discountReturnPath keeps the activate/deactivate buttons on whichever page
// they were pressed. The value is never taken from the request as a URL — the
// form only says "detail", and the path is built here — so this cannot be
// pushed into an open redirect.
func discountReturnPath(r *http.Request, id uuid.UUID) string {
	if r.FormValue("return_to") == "detail" {
		return "/admin/discounts/" + id.String()
	}
	return "/admin/discounts"
}

// handleAdminDiscountShow renders one discount: its coupon codes and their
// redemptions, the edit form, and its history.
func (d *Deps) handleAdminDiscountShow(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	props, err := d.discountShowProps(ctx, r, id)
	if err != nil {
		if errors.Is(err, app.ErrDiscountNotFound) {
			http.NotFound(w, r)
			return
		}
		Error(w, r, err)
		return
	}
	props.Error = r.URL.Query().Get("error")

	if IsHTMX(r) {
		admin.DiscountShowContent(*props).Render(ctx, w) //nolint:errcheck
		return
	}
	admin.DiscountShow(*props).Render(ctx, w) //nolint:errcheck
}

// discountShowRedemptionLimit caps the redemptions listed on a discount's page.
// The count above the list is the full total; the export (see
// docs/holiday-promos-TODO.md) is where the complete record will live.
const discountShowRedemptionLimit = 50

// discountShowProps gathers everything the detail page renders.
func (d *Deps) discountShowProps(ctx context.Context, r *http.Request, id uuid.UUID) (*admin.DiscountShowProps, error) {
	var discount *domain.Discount
	var codes []domain.CouponCode
	var activity []domain.AuditEntry
	var redemptions []domain.CouponRedemption
	var redemptionCount int

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		discount, txErr = d.DiscountService.GetDiscount(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		codes, txErr = d.DiscountService.ListCouponCodes(ctx, tx, id)
		if txErr != nil {
			return txErr
		}
		if discount.UsageLimit == domain.CouponUsageOncePerCustomer {
			redemptions, redemptionCount, txErr = d.DiscountService.ListRedemptions(ctx, tx, id, discountShowRedemptionLimit)
			if txErr != nil {
				return txErr
			}
		}
		activity, txErr = d.AuditQueryService.ListByResource(ctx, tx, "discount", id)
		return txErr
	})
	if err != nil {
		return nil, err
	}

	name, role := staffNameRole(r)
	return &admin.DiscountShowProps{
		Discount:        *discount,
		Codes:           codes,
		Redemptions:     redemptions,
		RedemptionCount: redemptionCount,
		Activity:        activity,
		MerchantTZ:      d.MerchantTZ,
		StaffName:       name,
		StaffRole:       role,
	}, nil
}

// handleAdminDiscountUpdate saves edits to an existing discount. Until this
// existed every rule on a discount was write-once: a wrong minimum order meant
// deactivating it and issuing a fresh code.
func (d *Deps) handleAdminDiscountUpdate(w http.ResponseWriter, r *http.Request) {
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

	fail := func(msg string) {
		http.Redirect(w, r, "/admin/discounts/"+id.String()+"?error="+url.QueryEscape(msg), http.StatusSeeOther)
	}

	discountType := domain.DiscountType(r.FormValue("type"))
	var value int
	switch discountType {
	case domain.DiscountTypePercentage:
		v, convErr := strconv.Atoi(strings.TrimSpace(r.FormValue("value")))
		if convErr != nil || v < 1 || v > 100 {
			fail("Percentage must be 1-100.")
			return
		}
		value = v
	case domain.DiscountTypeFixedAmount:
		cents, ok := parseDollars(r.FormValue("value"))
		if !ok || cents < 1 {
			fail("Amount must be a positive dollar value.")
			return
		}
		value = cents
	default:
		fail("Pick a discount type.")
		return
	}

	var minimumOrderCents *int
	if raw := strings.TrimSpace(r.FormValue("minimum_order")); raw != "" {
		cents, ok := parseDollars(raw)
		if !ok {
			fail("Minimum order must be a dollar value.")
			return
		}
		if cents > 0 {
			minimumOrderCents = &cents
		}
	}

	maxDiscountCents, ok := parseDiscountCap(r.FormValue("max_discount"))
	if !ok {
		fail("Most off per order must be a dollar value.")
		return
	}

	// Blank leaves eligibility as it is; anything else must be a real value.
	eligibility := domain.DiscountEligibility(r.FormValue("eligibility"))
	if eligibility != "" && !eligibility.Valid() {
		fail("Pick who can use the code.")
		return
	}
	appliesTo := domain.DiscountAppliesTo(r.FormValue("applies_to"))
	if appliesTo != "" && !appliesTo.Valid() {
		fail("Pick which orders the code works on.")
		return
	}

	startsAt, ok := parseMerchantDay(r.FormValue("starts_at"), d.MerchantTZ, false)
	if !ok {
		fail("Start date must be a valid date.")
		return
	}
	// The code works through the end of the chosen day, so store the start of
	// the next one — the same convention the create form uses.
	expiresAt, ok := parseMerchantDay(r.FormValue("expires_at"), d.MerchantTZ, true)
	if !ok {
		fail("Expiration date must be a valid date.")
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.DiscountService.Update(ctx, tx, id, app.EditDiscountParams{
			Name:              r.FormValue("name"),
			Description:       optionalText(r.FormValue("description")),
			Type:              discountType,
			Value:             value,
			MinimumOrderCents: minimumOrderCents,
			StartsAt:          startsAt,
			ExpiresAt:         expiresAt,
			Eligibility:       eligibility,
			AppliesTo:         appliesTo,
			MaxDiscountCents:  maxDiscountCents,
			FreeShipping:      r.FormValue("free_shipping") == "on",
		}, staffActor(r))
		return txErr
	})
	if err != nil {
		switch {
		case errors.Is(err, app.ErrDiscountNotFound):
			http.NotFound(w, r)
		case errors.Is(err, app.ErrReferralOfferInvalid):
			fail("This is the referral offer, so it has to stay for the first subscription order. Stop using it as the referral offer first.")
		case errors.Is(err, app.ErrDiscountInvalid):
			fail("Those settings are not valid. Check the value and the dates.")
		default:
			Error(w, r, err)
		}
		return
	}

	http.Redirect(w, r, "/admin/discounts/"+id.String(), http.StatusSeeOther)
}

// optionalText reads a free-text form field where blank means "unset". Update
// writes description unconditionally, so an omitted field would clear it.
func optionalText(raw string) *string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// parseMerchantDay reads a yyyy-mm-dd form field in merchant time. Blank yields
// nil. exclusiveEnd steps to the start of the following day, for fields that
// mean "valid through this day".
func parseMerchantDay(raw string, loc *time.Location, exclusiveEnd bool) (*time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	day, err := time.ParseInLocation("2006-01-02", raw, loc)
	if err != nil {
		return nil, false
	}
	if exclusiveEnd {
		day = day.AddDate(0, 0, 1)
	}
	return &day, true
}

// handleAdminDiscountBanner saves the line that promotes a discount in the
// storefront's offer strip. An empty line stops promoting it.
func (d *Deps) handleAdminDiscountBanner(w http.ResponseWriter, r *http.Request) {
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
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.DiscountService.SetBannerText(ctx, tx, id, r.PostFormValue("banner_text"), staffActor(r))
	})
	back := "/admin/discounts/" + id.String()
	switch {
	case err == nil:
		http.Redirect(w, r, back, http.StatusSeeOther)
	case errors.Is(err, app.ErrDiscountNotFound):
		http.NotFound(w, r)
	case errors.Is(err, app.ErrBannerTextTooLong):
		http.Redirect(w, r, back+"?error="+url.QueryEscape("The banner line can be at most "+strconv.Itoa(domain.MaxBannerTextLen)+" characters."), http.StatusSeeOther)
	default:
		Error(w, r, err)
	}
}

// parseDiscountCap reads the "most off per order" field. Blank or $0 means no
// cap; anything else must be a dollar value.
func parseDiscountCap(raw string) (*int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	cents, ok := parseDollars(raw)
	if !ok || cents < 0 {
		return nil, false
	}
	if cents == 0 {
		return nil, true
	}
	return &cents, true
}
