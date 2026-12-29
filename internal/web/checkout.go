package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/logging"
	mediapkg "github.com/dukerupert/hiri/internal/platform/media"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

// --- Request/Response types ---

type checkoutCartItem struct {
	VariantID    string `json:"variant_id"`
	ProductTitle string `json:"product_title"`
	// Tags are the coffee's DECAF / WHITE COFFEE / ESPRESSO ONLY stamps.
	Tags []string `json:"tags,omitempty"`
	// VariantLabel is the human-readable option summary ("Whole Bean · 12oz");
	// empty for single-variant products. The UI prefers it over the SKU.
	VariantLabel string `json:"variant_label,omitempty"`
	ThumbnailURL string `json:"thumbnail_url,omitempty"`
	SKU          string `json:"sku"`
	Quantity     int    `json:"quantity"`
	UnitPrice    int    `json:"unit_price"`
	LineTotal    int    `json:"line_total"`
}

type checkoutCartResponse struct {
	CartID   string             `json:"cart_id"`
	Items    []checkoutCartItem `json:"items"`
	Subtotal int                `json:"subtotal"`
	Currency string             `json:"currency"`
	// Prefill carries the signed-in customer's contact info and default
	// address so the Information step doesn't make returning customers
	// retype what we already know. Omitted for guests.
	Prefill *checkoutPrefill `json:"prefill,omitempty"`
	// Coupon reports a coupon already applied to this cart (and still
	// valid) so the checkout UI can show the applied state after a reload.
	Coupon *checkoutCartCoupon `json:"coupon,omitempty"`
	// PendingCoupon is a code a promo link left for this shopper, offered
	// only while the cart has no coupon. The UI applies it through the code
	// box, so a refusal reads the same as one typed by hand.
	PendingCoupon string `json:"pending_coupon,omitempty"`
	// FreeShippingRemaining is how many more cents (after the applied coupon)
	// clear the free-shipping threshold; 0 once met. Omitted when no threshold
	// is configured.
	FreeShippingRemaining *int `json:"free_shipping_remaining,omitempty"`
}

type checkoutCartCoupon struct {
	Code string `json:"code"`
	Name string `json:"name"`
	// FreeShipping is set when the code also waives shipping, so there is
	// no threshold to nudge the shopper toward.
	FreeShipping bool `json:"free_shipping,omitempty"`
}

type checkoutPrefill struct {
	Email      string `json:"email"`
	Phone      string `json:"phone,omitempty"`
	FirstName  string `json:"first_name,omitempty"`
	LastName   string `json:"last_name,omitempty"`
	Line1      string `json:"line1,omitempty"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city,omitempty"`
	State      string `json:"state,omitempty"`
	PostalCode string `json:"postal_code,omitempty"`
	Country    string `json:"country,omitempty"`
}

type checkoutAddressRequest struct {
	Email      string `json:"email"`
	Phone      string `json:"phone,omitempty"`
	FirstName  string `json:"first_name"`
	LastName   string `json:"last_name"`
	Line1      string `json:"line1"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city"`
	State      string `json:"state"`
	PostalCode string `json:"postal_code"`
	Country    string `json:"country"`
}

type checkoutAddressResponse struct {
	AddressID  string `json:"address_id"`
	CustomerID string `json:"customer_id"`
	// Local fulfillment options derived from the saved zip + merchant config.
	// EligibleLocalMethods is empty for non-local zips; otherwise it contains
	// any combination of "local_delivery" and "pickup". The Svelte client uses
	// it to render a method radio + the supporting copy fields.
	EligibleLocalMethods    []string `json:"eligible_local_methods"`
	LocalPickupInstructions string   `json:"local_pickup_instructions,omitempty"`
	LocalDeliveryDays       string   `json:"local_delivery_days,omitempty"`
	// LocalDeliveryDate is the specific run an order placed right now would
	// ride ("Thursday, August 13"), and LocalDeliveryCutoff the order-by time
	// that decided it ("9am"). Both empty when no delivery schedule is
	// configured — the client falls back to LocalDeliveryDays phrasing.
	//
	// Computed at address time so the customer sees the real date before
	// paying rather than discovering it in the confirmation email. The order
	// is scheduled against a freshly computed date at placement, so a checkout
	// left open across the cutoff cannot lock in a stale promise.
	LocalDeliveryDate   string `json:"local_delivery_date,omitempty"`
	LocalDeliveryCutoff string `json:"local_delivery_cutoff,omitempty"`
	// PreferredLocalFulfillment is the customer's saved choice ("pickup" or
	// "local_delivery"), or "" if they haven't set one. Used as the default
	// selection so repeat customers don't re-pick at every checkout.
	PreferredLocalFulfillment string `json:"preferred_local_fulfillment,omitempty"`
}

type checkoutApplyCouponRequest struct {
	CartID string `json:"cart_id"`
	Code   string `json:"code"`
	// CustomerID is sent once the information step has named the shopper, so
	// a code they have already used is refused at the box rather than at the
	// payment step. Optional: the box is usable before that step.
	CustomerID string `json:"customer_id,omitempty"`
}

type checkoutApplyCouponResponse struct {
	Valid         bool   `json:"valid"`
	DiscountName  string `json:"discount_name,omitempty"`
	DiscountType  string `json:"discount_type,omitempty"`
	DiscountValue int    `json:"discount_value,omitempty"`
	ErrorMessage  string `json:"error_message,omitempty"`
	// SignInURL is set when the code is for members and the shopper is not
	// signed in. Signing in keeps the cart (its cookie is not the session's),
	// and the login page returns them here.
	SignInURL string `json:"sign_in_url,omitempty"`
}

type checkoutRemoveCouponRequest struct {
	CartID string `json:"cart_id"`
}

type checkoutPaymentIntentRequest struct {
	CartID         string `json:"cart_id"`
	AddressID      string `json:"address_id"`
	CustomerID     string `json:"customer_id"`
	ShippingMethod string `json:"shipping_method,omitempty"` // "pickup" | "local_delivery" | "" (auto)
	// MarketingOptIn is checkout's marketing-email box, checked by default.
	// Absent (an older bundle) reads as false, so nobody is subscribed
	// without having seen the box.
	MarketingOptIn bool `json:"marketing_opt_in,omitempty"`
}

type checkoutPaymentIntentResponse struct {
	ClientSecret  string `json:"client_secret"`
	Amount        int    `json:"amount"`
	Currency      string `json:"currency"`
	Subtotal      int    `json:"subtotal"`
	DiscountTotal int    `json:"discount_total"`
	DiscountName  string `json:"discount_name,omitempty"`
	CouponCode    string `json:"coupon_code,omitempty"`
	TaxTotal      int    `json:"tax_total"`
	TaxLabel      string `json:"tax_label,omitempty"`
	ShippingTotal int    `json:"shipping_total"`
	ShippingLabel string `json:"shipping_label,omitempty"`
	// CouponNotice says why a coupon on the cart was dropped while pricing
	// this intent — typically a once-per-customer code applied before the
	// shopper was known, who turns out to have used it. The coupon has been
	// taken off the cart; the client shows this beside the code box.
	CouponNotice string `json:"coupon_notice,omitempty"`
	// CouponSignInURL accompanies a notice that the dropped code is for
	// members, as checkoutApplyCouponResponse.SignInURL does at the code box.
	CouponSignInURL string `json:"coupon_sign_in_url,omitempty"`
	// FreeShippingRemaining is set only when the order ships by carrier and a
	// threshold is configured — pickup and local delivery are already free, so
	// there is nothing to nudge toward.
	FreeShippingRemaining *int `json:"free_shipping_remaining,omitempty"`
}

type checkoutConfirmRequest struct {
	CartID          string `json:"cart_id"`
	CustomerID      string `json:"customer_id"`
	AddressID       string `json:"address_id"`
	PaymentIntentID string `json:"payment_intent_id"`
}

type checkoutConfirmResponse struct {
	OrderID     string `json:"order_id"`
	OrderNumber string `json:"order_number"`
	Redirect    string `json:"redirect"`
}

// --- Handlers ---

// handleCheckoutPage renders the checkout page with the Svelte mount point.
func (d *Deps) handleCheckoutPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cartID := getCartID(r)

	cartIDStr := ""
	if cartID != nil {
		cartIDStr = cartID.String()
	}

	stripeKey := os.Getenv("STRIPE_PUBLISHABLE_KEY")
	cartCount := d.cartItemCountFromCookie(r)

	props := storefront.CheckoutPageProps{
		CartID:    cartIDStr,
		StripeKey: stripeKey,
		CartCount: cartCount,
	}

	// Build the begin_checkout payload from cart contents. Best-effort — if the
	// cart can't be loaded we still render the page; just no GA event fires.
	if cartID != nil {
		if analytics, err := d.loadCheckoutAnalytics(ctx, *cartID); err == nil && analytics != nil {
			props.Analytics = analytics
		} else if err != nil {
			logging.FromContext(ctx).Warn("checkout page: load analytics", "error", err)
		}
	}

	if IsHTMX(r) {
		storefront.CheckoutContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.CheckoutPage(props).Render(ctx, w) //nolint:errcheck
}

// loadCheckoutAnalytics resolves cart items into a GA4 begin_checkout payload.
// Returns nil (no error) when the cart is empty.
func (d *Deps) loadCheckoutAnalytics(ctx context.Context, cartID uuid.UUID) (*storefront.CheckoutAnalytics, error) {
	var analytics storefront.CheckoutAnalytics
	analytics.Currency = "USD"

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		items, txErr := d.CartService.ListItems(ctx, tx, cartID)
		if txErr != nil {
			return fmt.Errorf("list cart items: %w", txErr)
		}
		if len(items) == 0 {
			return nil
		}
		productCache := map[uuid.UUID]*domain.Product{}
		out := make([]storefront.CheckoutAnalyticsItem, 0, len(items))
		var subtotal int
		for _, ci := range items {
			variant, vErr := d.CatalogService.GetVariant(ctx, tx, ci.VariantID)
			if vErr != nil {
				return fmt.Errorf("get variant: %w", vErr)
			}
			product, ok := productCache[variant.ProductID]
			if !ok {
				product, vErr = d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
				if vErr != nil {
					return fmt.Errorf("get product: %w", vErr)
				}
				productCache[variant.ProductID] = product
			}
			price, pErr := d.PricingService.GetBasePrice(ctx, tx, ci.VariantID, "USD")
			var unitCents int
			if pErr == nil && price != nil {
				unitCents = price.Amount
			}
			subtotal += unitCents * ci.Quantity
			out = append(out, storefront.CheckoutAnalyticsItem{
				ItemID:      product.ID.String(),
				ItemName:    product.Title,
				ItemVariant: variant.SKU,
				PriceCents:  unitCents,
				Quantity:    ci.Quantity,
			})
		}
		analytics.ValueCents = subtotal
		analytics.Items = out
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(analytics.Items) == 0 {
		return nil, nil
	}
	return &analytics, nil
}

// handleCheckoutCart returns cart contents for the checkout UI.
func (d *Deps) handleCheckoutCart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.FromContext(ctx)

	cartID := getCartID(r)
	if cartID == nil {
		JSON(w, http.StatusOK, checkoutCartResponse{Items: []checkoutCartItem{}})
		return
	}

	var resp checkoutCartResponse

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		cart, txErr := d.CartService.GetOrCreateCart(ctx, tx, cartID)
		if txErr != nil {
			return txErr
		}
		resp.CartID = cart.ID.String()
		resp.Currency = cart.CurrencyCode

		items, txErr := d.CartService.ListItems(ctx, tx, cart.ID)
		if txErr != nil {
			return txErr
		}

		for _, ci := range items {
			variant, vErr := d.CatalogService.GetVariant(ctx, tx, ci.VariantID)
			if vErr != nil {
				return vErr
			}
			product, pErr := d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
			if pErr != nil {
				return pErr
			}
			label, lErr := d.CatalogService.VariantLabel(ctx, tx, ci.VariantID)
			if lErr != nil {
				return lErr
			}
			coffee, aErr := productCoffeeAttrs(ctx, tx, d, product.ID)
			if aErr != nil {
				return aErr
			}
			thumbnailURL := ""
			if media, mErr := d.CatalogService.ListProductMedia(ctx, tx, product.ID); mErr != nil {
				return mErr
			} else if len(media) > 0 {
				thumbnailURL = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantThumbnail)
			}

			lineTotal := ci.UnitPrice * ci.Quantity
			resp.Subtotal += lineTotal

			resp.Items = append(resp.Items, checkoutCartItem{
				VariantID:    ci.VariantID.String(),
				ProductTitle: product.Title,
				Tags:         storefront.CoffeeTags(coffee),
				VariantLabel: label,
				ThumbnailURL: thumbnailURL,
				SKU:          variant.SKU,
				Quantity:     ci.Quantity,
				UnitPrice:    ci.UnitPrice,
				LineTotal:    lineTotal,
			})
		}

		// Surface the applied coupon (if still valid) so the UI can restore
		// the applied state on reload. Same rules as the payment intent; a
		// signed-in shopper is known here, so a code they have already used
		// is not shown as applied.
		discountCents, coupon := d.appliedCouponDiscount(ctx, tx, cart.AppliedCouponCodeID, resp.Subtotal)
		resp.Coupon = coupon
		if coupon == nil {
			resp.PendingCoupon = d.pendingPromoFor(ctx, tx, r, domain.DiscountAppliesToOneTime)
		}

		shipCfg, txErr := d.CheckoutService.GetShippingConfig(ctx, tx)
		if txErr != nil {
			return fmt.Errorf("get shipping config: %w", txErr)
		}
		if coupon == nil || !coupon.FreeShipping {
			if remaining, ok := shipCfg.FreeShippingRemaining(resp.Subtotal - discountCents); ok {
				resp.FreeShippingRemaining = &remaining
			}
		}

		if customer, ok := auth.CustomerFromContext(ctx); ok {
			prefill, pErr := d.checkoutPrefillForCustomer(ctx, tx, customer)
			if pErr != nil {
				// Prefill is a convenience — never fail the cart load over it.
				logger.Warn("checkout cart: load prefill", "error", pErr)
			} else {
				resp.Prefill = prefill
			}
		}
		return nil
	})
	if err != nil {
		logger.Error("checkout cart", "error", err)
		recordRequestError(r.Context(), err, http.StatusInternalServerError)
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load cart"})
		return
	}

	if resp.Items == nil {
		resp.Items = []checkoutCartItem{}
	}

	JSON(w, http.StatusOK, resp)
}

// checkoutPrefillForCustomer builds the Information-step prefill for a
// signed-in customer: contact details plus their default address (the
// address list is ordered default-first). Non-US addresses are skipped —
// the checkout form only ships domestically — but contact info still
// prefills. The name on the address wins over the account name because
// it's what the customer last shipped under.
func (d *Deps) checkoutPrefillForCustomer(ctx context.Context, tx pgx.Tx, customer *domain.Customer) (*checkoutPrefill, error) {
	prefill := &checkoutPrefill{
		Email:     customer.Email,
		FirstName: customer.FirstName,
		LastName:  customer.LastName,
	}
	if customer.Phone != nil {
		prefill.Phone = *customer.Phone
	}

	addresses, err := d.CustomerService.ListAddresses(ctx, tx, customer.ID)
	if err != nil {
		return nil, fmt.Errorf("list addresses: %w", err)
	}
	for _, addr := range addresses {
		if addr.CountryCode != "" && addr.CountryCode != "US" {
			continue
		}
		if addr.FirstName != "" {
			prefill.FirstName = addr.FirstName
		}
		if addr.LastName != "" {
			prefill.LastName = addr.LastName
		}
		prefill.Line1 = addr.Line1
		if addr.Line2 != nil {
			prefill.Line2 = *addr.Line2
		}
		prefill.City = addr.City
		prefill.State = addr.State
		prefill.PostalCode = addr.PostalCode
		prefill.Country = "US"
		break
	}
	return prefill, nil
}

// handleCheckoutAddress validates and saves a shipping address, creating a guest customer if needed.
func (d *Deps) handleCheckoutAddress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.FromContext(ctx)

	var req checkoutAddressRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	validationErrors := map[string]string{}
	if strings.TrimSpace(req.Email) == "" {
		validationErrors["email"] = "Email is required"
	}
	if strings.TrimSpace(req.FirstName) == "" {
		validationErrors["first_name"] = "First name is required"
	}
	if strings.TrimSpace(req.LastName) == "" {
		validationErrors["last_name"] = "Last name is required"
	}
	if strings.TrimSpace(req.Line1) == "" {
		validationErrors["line1"] = "Address is required"
	}
	if strings.TrimSpace(req.City) == "" {
		validationErrors["city"] = "City is required"
	}
	if strings.TrimSpace(req.State) == "" {
		validationErrors["state"] = "State is required"
	}
	if strings.TrimSpace(req.Country) == "" {
		req.Country = "US"
	}
	if strings.TrimSpace(req.PostalCode) == "" {
		validationErrors["postal_code"] = "Postal code is required"
	} else if !domain.ValidPostalCode(req.PostalCode, req.Country) {
		validationErrors["postal_code"] = "Enter a 5-digit ZIP code"
	}

	if len(validationErrors) > 0 {
		JSON(w, http.StatusUnprocessableEntity, map[string]any{"errors": validationErrors})
		return
	}

	var resp checkoutAddressResponse

	trimmedPhone := strings.TrimSpace(req.Phone)

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		// Find or create guest customer by email
		customer, txErr := d.CustomerService.GetCustomerByEmail(ctx, tx, req.Email)
		if txErr != nil {
			if !errors.Is(txErr, app.ErrCustomerNotFound) {
				return fmt.Errorf("lookup customer: %w", txErr)
			}
			var phone *string
			if trimmedPhone != "" {
				phone = &trimmedPhone
			}
			customer, txErr = d.CustomerService.CreateRetail(ctx, tx, req.Email, req.FirstName, req.LastName, phone)
			if txErr != nil {
				return fmt.Errorf("create guest customer: %w", txErr)
			}
		} else if trimmedPhone != "" {
			// Returning customer: only mutate the saved phone when the request
			// is from an authenticated session whose customer matches the
			// looked-up email. Guests typing someone else's email must not be
			// able to overwrite that customer's notification number.
			if sessionCustomer, ok := auth.CustomerFromContext(ctx); ok && sessionCustomer.ID == customer.ID {
				if customer.Phone == nil || *customer.Phone != trimmedPhone {
					actor := app.Actor{
						Type: domain.AuditActorTypeCustomer,
						ID:   &customer.ID,
						Name: customer.Email,
					}
					if _, phoneErr := d.CustomerService.UpdatePhone(ctx, tx, customer.ID, &trimmedPhone, actor); phoneErr != nil {
						return fmt.Errorf("update phone: %w", phoneErr)
					}
				}
			}
		}
		resp.CustomerID = customer.ID.String()

		var line2 *string
		if req.Line2 != "" {
			line2 = &req.Line2
		}
		actor := app.Actor{
			Type: domain.AuditActorTypeCustomer,
			ID:   &customer.ID,
			Name: customer.Email,
		}
		// Reuse the customer's existing row for this destination. Retail
		// customers reorder, and a new row per order is what filled address
		// books with copies of one house.
		addr, txErr := d.CustomerService.FindOrCreateAddress(ctx, tx, customer.ID, store.CreateAddressParams{
			CustomerID:  &customer.ID,
			FirstName:   req.FirstName,
			LastName:    req.LastName,
			Line1:       req.Line1,
			Line2:       line2,
			City:        req.City,
			State:       req.State,
			PostalCode:  req.PostalCode,
			CountryCode: req.Country,
		}, actor)
		if txErr != nil {
			return fmt.Errorf("create address: %w", txErr)
		}
		resp.AddressID = addr.ID.String()

		// Local fulfillment eligibility for this address. Populated for any
		// local zip (even with one option enabled) so the Svelte client can
		// render the corresponding copy without re-fetching the config.
		cfg, txErr := d.CheckoutService.GetShippingConfig(ctx, tx)
		if txErr != nil {
			return fmt.Errorf("get shipping config: %w", txErr)
		}
		methods := cfg.EligibleLocalMethods(addr.PostalCode)
		resp.EligibleLocalMethods = make([]string, 0, len(methods))
		for _, m := range methods {
			resp.EligibleLocalMethods = append(resp.EligibleLocalMethods, string(m))
		}
		if len(methods) > 0 {
			resp.LocalPickupInstructions = cfg.LocalPickupInstructions
			resp.LocalDeliveryDays = cfg.DeliveryDaysLabel()
			if date, ok := cfg.NextDeliveryDate(time.Now(), d.MerchantTZ); ok {
				resp.LocalDeliveryDate = domain.DeliveryDateLabel(date)
				resp.LocalDeliveryCutoff = cfg.CutoffLabel()
			}
			if customer.PreferredLocalFulfillment != nil {
				resp.PreferredLocalFulfillment = string(*customer.PreferredLocalFulfillment)
			}
		}

		return nil
	})
	if err != nil {
		logger.Error("checkout address", "error", err)
		recordRequestError(r.Context(), err, http.StatusInternalServerError)
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save address"})
		return
	}

	JSON(w, http.StatusOK, resp)
}

// handleCheckoutApplyCoupon validates and applies a coupon code to the cart.
func (d *Deps) handleCheckoutApplyCoupon(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.FromContext(ctx)

	var req checkoutApplyCouponRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	// Normalize once — codes are stored uppercase, and both the validation
	// and the follow-up lookup below must agree on the exact string.
	code := strings.ToUpper(strings.TrimSpace(req.Code))
	if code == "" {
		JSON(w, http.StatusOK, checkoutApplyCouponResponse{
			Valid:        false,
			ErrorMessage: "Please enter a coupon code.",
		})
		return
	}

	cartID, err := uuid.Parse(req.CartID)
	if err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid cart_id"})
		return
	}
	var use app.CouponUse
	if customer, ok := auth.CustomerFromContext(ctx); ok {
		use.SignedInCustomerID = &customer.ID
	}
	if req.CustomerID != "" {
		customerID, parseErr := uuid.Parse(req.CustomerID)
		if parseErr != nil {
			JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid customer_id"})
			return
		}
		use.CustomerID = &customerID
	}

	var resp checkoutApplyCouponResponse
	var refusal error // why the code was refused, if it was

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		items, txErr := d.CartService.ListItems(ctx, tx, cartID)
		if txErr != nil {
			return fmt.Errorf("list cart items: %w", txErr)
		}
		var subtotal int
		for _, ci := range items {
			subtotal += ci.UnitPrice * ci.Quantity
		}

		discount, coupon, txErr := d.CheckoutService.ApplyCoupon(ctx, tx, code, subtotal, use)
		if txErr != nil {
			msg, label, ok := couponRefusal(txErr)
			if !ok {
				return txErr
			}
			d.Metrics.CouponRejected.WithLabelValues(label).Inc()
			refusal = txErr
			resp = checkoutApplyCouponResponse{ErrorMessage: msg}
			if errors.Is(txErr, app.ErrCouponSignInRequired) {
				resp.SignInURL = checkoutSignInURL
			}
			return nil
		}

		// Apply to cart.
		_, txErr = d.OrderService.UpdateCartDiscount(ctx, tx, cartID, &discount.ID, &coupon.ID)
		if txErr != nil {
			return fmt.Errorf("update cart discount: %w", txErr)
		}

		d.Metrics.CouponApplied.Inc()
		resp = checkoutApplyCouponResponse{
			Valid:         true,
			DiscountName:  discount.Name,
			DiscountType:  string(discount.Type),
			DiscountValue: discount.Value,
		}
		return nil
	})
	if err != nil {
		logger.Error("apply coupon", "error", err)
		recordRequestError(r.Context(), err, http.StatusInternalServerError)
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to apply coupon"})
		return
	}

	// A promo link's code is done with once the cart holds a code, or once
	// it is refused in a way no checkout would accept. A signup code refused
	// here is still good on the subscribe page, so it is kept.
	if pending := pendingPromo(r); pending != "" &&
		(resp.Valid || (pending == code && app.CouponDeadEverywhere(refusal))) {
		clearPendingPromo(w)
	}
	JSON(w, http.StatusOK, resp)
}

// handleCheckoutRemoveCoupon removes the applied coupon from the cart.
func (d *Deps) handleCheckoutRemoveCoupon(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.FromContext(ctx)

	var req checkoutRemoveCouponRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	cartID, err := uuid.Parse(req.CartID)
	if err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid cart_id"})
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.OrderService.UpdateCartDiscount(ctx, tx, cartID, nil, nil)
		return txErr
	})
	if err != nil {
		logger.Error("remove coupon", "error", err)
		recordRequestError(r.Context(), err, http.StatusInternalServerError)
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to remove coupon"})
		return
	}

	JSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

// handleCheckoutPaymentIntent creates a Stripe PaymentIntent and a pending
// order linked to it. The order is created BEFORE the customer authorizes
// payment so async/redirect-based methods (Klarna, Affirm) have an order to
// transition once the webhook fires — even if the customer never returns to
// the redirect-back URL. The order starts in status=pending,
// payment_status=awaiting and is moved forward by ConfirmCheckoutPayment
// from either the /checkout/confirm endpoint or the
// payment_intent.succeeded webhook (whichever wins the race).
func (d *Deps) handleCheckoutPaymentIntent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.FromContext(ctx)

	d.Metrics.CheckoutStarted.WithLabelValues("retail").Inc()

	var req checkoutPaymentIntentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	cartID, err := uuid.Parse(req.CartID)
	if err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid cart_id"})
		return
	}
	addressID, err := uuid.Parse(req.AddressID)
	if err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid address_id"})
		return
	}
	customerID, err := uuid.Parse(req.CustomerID)
	if err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid customer_id"})
		return
	}

	// The session's customer, if any. customerID above is whoever the
	// information step resolved from the email typed in; only the session
	// can vouch for a members-only coupon.
	var signedIn *uuid.UUID
	if customer, ok := auth.CustomerFromContext(ctx); ok {
		signedIn = &customer.ID
	}

	// Phase 1: load cart + compute totals (tx, no external calls).
	var (
		subtotal        int
		discountTotal   int
		discountName    string
		couponCode      string
		couponNotice    string
		couponSignInURL string
		taxTotal        int
		taxLabel        string
		shippingTotal   int
		shippingLabel   string
		shippingAddr    *domain.Address
		orderItems      []app.CartItem
		chosenMethod    *domain.ShippingMethod

		freeShippingRemaining *int
		// couponFreeShipping: the applied code waives shipping on this order.
		couponFreeShipping bool
	)

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		items, txErr := d.CartService.ListItems(ctx, tx, cartID)
		if txErr != nil {
			return fmt.Errorf("list cart items: %w", txErr)
		}
		if len(items) == 0 {
			return app.ErrCartEmpty
		}

		// Build subtotal, tax line items, and the order-items snapshot.
		//
		// The prices come from CheckoutService.PriceLines, which is also what
		// PlaceOrder prices this order with in phase 3. That is the point: the
		// amount authorised below and the subtotal the order records are one
		// calculation rather than two that happen to agree.
		//
		// BasePrice, because that is what the retail cart holds. The storefront
		// adds items through CartService.AddItem, which prices at base, and
		// nothing reprices a retail cart afterwards; the checkout page sums its
		// lines from the cart and takes the total from this endpoint. Resolving
		// through the customer's price list here would charge a card one
		// number while the page shows lines adding up to another, for any
		// customer staff have put on a list. Phase 3 passes the same flag so the
		// two pricings agree.
		priced, txErr := d.CheckoutService.PriceLines(ctx, tx, app.PriceLinesParams{
			CustomerID:   customerID,
			CurrencyCode: "USD",
			Lines:        cartOrderLines(items),
			BasePrice:    true,
		})
		if txErr != nil {
			return txErr
		}
		subtotal = priced.Subtotal
		orderItems = priced.Items

		taxLineItems := make([]domain.TaxLineItem, len(orderItems))
		for i, li := range orderItems {
			variant, vErr := d.CatalogService.GetVariant(ctx, tx, li.VariantID)
			if vErr != nil {
				return fmt.Errorf("get variant for tax: %w", vErr)
			}
			product, pErr := d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
			if pErr != nil {
				return fmt.Errorf("get product for tax: %w", pErr)
			}

			taxLineItems[i] = domain.TaxLineItem{
				LineIndex: i,
				Subtotal:  li.UnitPrice * li.Quantity,
				TaxExempt: product.TaxExempt,
			}
		}

		cart, txErr := d.CartService.GetCart(ctx, tx, cartID)
		if txErr != nil {
			return fmt.Errorf("get cart: %w", txErr)
		}
		if cart.AppliedCouponCodeID != nil {
			discount, cc, ccErr := d.CheckoutService.CheckAppliedCoupon(ctx, tx, *cart.AppliedCouponCodeID, subtotal, app.CouponUse{
				CustomerID:         &customerID,
				SignedInCustomerID: signedIn,
			})
			switch msg, label, refused := couponRefusal(ccErr); {
			case ccErr == nil:
				discountTotal = discount.AmountOff(subtotal)
				discountName = discount.Name
				couponCode = cc.Code
				couponFreeShipping = discount.FreeShipping
			case refused:
				// Price without it, take it off the cart so the summary and
				// the next intent agree, and say why. This used to drop the
				// discount silently, leaving the shopper looking at a higher
				// total with no explanation.
				d.Metrics.CouponRejected.WithLabelValues(label).Inc()
				if _, clearErr := d.OrderService.UpdateCartDiscount(ctx, tx, cartID, nil, nil); clearErr != nil {
					return fmt.Errorf("clear refused coupon: %w", clearErr)
				}
				couponNotice = msg
				if errors.Is(ccErr, app.ErrCouponSignInRequired) {
					couponSignInURL = checkoutSignInURL
				}
			default:
				return fmt.Errorf("check applied coupon: %w", ccErr)
			}
		}

		// Tax is on the discounted subtotal, spread across the lines in
		// proportion. At 100% off that is nothing: the guard used to require a
		// positive discounted subtotal, which skipped the spread exactly then
		// and taxed a free order on its full price.
		discountedSubtotal := subtotal - discountTotal
		for i := range taxLineItems {
			if discountTotal > 0 && subtotal > 0 {
				ratio := float64(discountedSubtotal) / float64(subtotal)
				taxLineItems[i].Subtotal = int(float64(taxLineItems[i].Subtotal) * ratio)
			}
		}

		customer, txErr := d.CustomerService.GetCustomer(ctx, tx, customerID)
		if txErr != nil {
			return fmt.Errorf("get customer for tax: %w", txErr)
		}

		// Read the address as this customer's own. addressID and customerID
		// are both client-submitted JSON, and what is read here is used for
		// tax and sent to Stripe as the intent's shipping address, so it has
		// to be checked before either happens, not by PlaceOrder afterwards.
		// The lookup is scoped to customerID: an address that belongs to
		// someone else and one that does not exist both come back as
		// ErrAddressNotFound, and are answered identically below, with nothing
		// sent to Stripe. A guest checks out as the customer the address step
		// created for them, and that step created the address under it.
		shippingAddr, txErr = d.CustomerService.GetAddress(ctx, tx, addressID, customerID)
		if txErr != nil {
			return fmt.Errorf("get address: %w", txErr)
		}

		// Guard the fields tax + shipping depend on. A blank state means tax
		// can't be computed and a blank ZIP breaks shipping/local eligibility —
		// surface that as a fixable error pointing back to the address step
		// instead of failing the calculation with an opaque 500 downstream.
		if !addressShippable(shippingAddr) {
			return app.ErrAddressIncomplete
		}

		taxResult, txErr := d.CheckoutService.CalculateTax(ctx, tx, taxLineItems, customer.TaxExempt, shippingAddr.State)
		if txErr != nil {
			return fmt.Errorf("calculate tax: %w", txErr)
		}
		taxTotal = taxResult.TaxTotal
		taxLabel = taxResult.Label

		shipCfg, txErr := d.CheckoutService.GetShippingConfig(ctx, tx)
		if txErr != nil {
			return fmt.Errorf("get shipping config: %w", txErr)
		}

		// Resolve the chosen fulfillment method first, then price shipping off
		// it. The Svelte client sends a value when the zip is local; validate
		// against the merchant config instead of trusting the input. If the
		// customer has a saved preference and didn't send a method, fall back to
		// it before defaulting to the first eligible option. A local customer may
		// opt out of free local fulfillment and have it mailed — that "shipped"
		// choice is priced like any other shipment (flat rate, waived over the
		// free-ship threshold) even though the zip is local.
		eligible := shipCfg.EligibleLocalMethods(shippingAddr.PostalCode)
		chosenMethod = resolveLocalMethod(eligible, req.ShippingMethod, customer.PreferredLocalFulfillment)
		shippingTotal = shipCfg.CalculateForMethod(discountedSubtotal, shippingAddr.PostalCode, chosenMethod)
		if couponFreeShipping {
			shippingTotal = 0
		}
		shippingLabel = shippingDisplayLabel(shipCfg, shippingTotal, shippingAddr.PostalCode, chosenMethod)
		if !couponFreeShipping && (chosenMethod == nil || *chosenMethod == domain.ShippingMethodShipped) {
			if remaining, ok := shipCfg.FreeShippingRemaining(discountedSubtotal); ok {
				freeShippingRemaining = &remaining
			}
		}

		return nil
	})
	if err != nil {
		logger.Error("checkout payment-intent: phase 1", "error", err)
		switch {
		case errors.Is(err, app.ErrCartEmpty):
			d.Metrics.CheckoutFailed.WithLabelValues("retail", "validation_error").Inc()
			JSON(w, http.StatusUnprocessableEntity, map[string]string{
				"error": "Your cart is empty. Add something before checking out.",
				"code":  "cart_empty",
			})
		case errors.Is(err, app.ErrAddressIncomplete):
			d.Metrics.CheckoutFailed.WithLabelValues("retail", "address_incomplete").Inc()
			JSON(w, http.StatusUnprocessableEntity, map[string]string{
				"error": "Your shipping address is missing its street, city, state, or ZIP. Go back and finish it so we can price shipping and tax.",
				"code":  "address_incomplete",
			})
		case errors.Is(err, app.ErrAddressNotFound):
			d.Metrics.CheckoutFailed.WithLabelValues("retail", "address_incomplete").Inc()
			JSON(w, http.StatusUnprocessableEntity, map[string]string{
				"error": "We couldn't find that shipping address. Go back and re-enter it.",
				"code":  "address_incomplete",
			})
		default:
			d.Metrics.CheckoutFailed.WithLabelValues("retail", "internal_error").Inc()
			recordRequestError(r.Context(), err, http.StatusInternalServerError)
			JSON(w, http.StatusInternalServerError, map[string]string{
				"error": "Something went wrong preparing your payment. Please try again — if it keeps happening, your cart is saved.",
			})
		}
		return
	}

	totalCents := subtotal - discountTotal + shippingTotal + taxTotal

	// Phase 2: create Stripe PaymentIntent (external — no tx).
	pi, err := d.PaymentProvider.CreatePaymentIntent(ctx, payments.CreatePaymentIntentRequest{
		AmountCents: int64(totalCents),
		Currency:    "usd",
		Metadata: map[string]string{
			"cart_id":     cartID.String(),
			"customer_id": customerID.String(),
			"address_id":  addressID.String(),
			// Carried on the intent, not in the browser, because a redirect
			// method (Klarna) leaves the page and confirms from a fresh load.
			marketingOptInKey: strconv.FormatBool(req.MarketingOptIn),
		},
		ShippingAddress: &payments.ShippingAddress{
			Name:       shippingAddr.FirstName + " " + shippingAddr.LastName,
			Line1:      shippingAddr.Line1,
			Line2:      ptrToString(shippingAddr.Line2),
			City:       shippingAddr.City,
			State:      shippingAddr.State,
			PostalCode: shippingAddr.PostalCode,
			Country:    shippingAddr.CountryCode,
		},
	})
	if err != nil {
		logger.Error("create payment intent", "error", err)
		recordRequestError(r.Context(), err, http.StatusInternalServerError)
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create payment"})
		return
	}

	// Phase 3: place the order in pending+awaiting and link it to the PI.
	// The cart_id is stashed on order.Metadata so ConfirmCheckoutPayment can
	// find and delete the cart later. A coupon applied at phase 1 is priced
	// into the order and recorded on it, but not redeemed until the payment is
	// captured — this endpoint re-runs on every method or pricing change, and
	// an order superseded by the next run must not have spent the code.
	var couponCodePtr *string
	if couponCode != "" {
		couponCodePtr = &couponCode
	}
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		order, txErr := d.CheckoutService.PlaceOrder(ctx, tx, app.PlaceOrderParams{
			CustomerID:         customerID,
			Items:              orderItems,
			ShippingAddressID:  addressID,
			BillingAddressID:   addressID,
			CurrencyCode:       "USD",
			CouponCode:         couponCodePtr,
			SignedInCustomerID: signedIn,
			BasePrice:          true, // as phase 1 priced them; see there
			ShippingCents:      shippingTotal,
			TaxCents:           taxTotal,
			ShippingMethod:     chosenMethod,
			Metadata: map[string]any{
				"cart_id":           cartID.String(),
				"payment_intent_id": pi.ID,
			},
		}, app.Actor{
			Type: domain.AuditActorTypeCustomer,
			ID:   &customerID,
			Name: "guest checkout",
		})
		if txErr != nil {
			// Deliberately unwrapped, unlike its sibling below. This error is
			// what the shopper is answered from — failCheckout hands it to
			// mapError, and several sentinels are mapped to their own sentence —
			// so a "place order:" prefix here is a prefix on the sentence they
			// read. The phase is already on the log line below.
			return txErr
		}
		if _, txErr := d.OrderService.UpdateStripePaymentIntentID(ctx, tx, order.ID, pi.ID); txErr != nil {
			return fmt.Errorf("link payment intent: %w", txErr)
		}
		return nil
	})
	if err != nil {
		logger.Error("checkout payment-intent: phase 3", "error", err, "payment_intent_id", pi.ID)
		// Best-effort cancel the orphaned PI so the customer can retry. If
		// the cancel call fails too, the intent stays payable at Stripe (card
		// intents do not expire) and has no order for the sweep to find.
		if cancelErr := d.PaymentProvider.CancelPaymentIntent(ctx, pi.ID); cancelErr != nil {
			logger.Warn("orphaned payment intent cancel failed", "payment_intent_id", pi.ID, "error", cancelErr)
		}
		// The coupon race keeps its own answer. It is the one refusal here with
		// a sentence written for the shopper — someone else spent the code in
		// the seconds they were paying — and mapError's generic "already exists"
		// at 409 is not it. Everything else, including every sentinel added
		// after this was written, goes through the one rule.
		if errors.Is(err, app.ErrCouponAlreadyUsed) {
			d.Metrics.CheckoutFailed.WithLabelValues("retail", "coupon_redeemed").Inc()
			JSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "coupon was just used by another customer"})
			return
		}
		d.failCheckout(w, r, "retail", err)
		return
	}

	JSON(w, http.StatusOK, checkoutPaymentIntentResponse{
		ClientSecret:    pi.ClientSecret,
		Amount:          totalCents,
		Currency:        "usd",
		Subtotal:        subtotal,
		DiscountTotal:   discountTotal,
		DiscountName:    discountName,
		CouponCode:      couponCode,
		TaxTotal:        taxTotal,
		TaxLabel:        taxLabel,
		ShippingTotal:   shippingTotal,
		ShippingLabel:   shippingLabel,
		CouponNotice:    couponNotice,
		CouponSignInURL: couponSignInURL,

		FreeShippingRemaining: freeShippingRemaining,
	})
}

// checkoutSignInURL sends a shopper to sign in and back to checkout. Their cart
// survives: its cookie is not the session's.
var checkoutSignInURL = "/account/login?next=" + url.QueryEscape("/checkout")

// couponRefusal is the shopper-facing sentence and metric label for a coupon
// the rules refused. ok is false for anything else, which callers treat as a
// real failure.
func couponRefusal(err error) (msg, label string, ok bool) {
	switch {
	case err == nil:
		return "", "", false
	case errors.Is(err, app.ErrCouponNotFound):
		return "That code doesn't look right.", "not_found", true
	case errors.Is(err, app.ErrCouponAlreadyUsed):
		return "That code has already been used.", "already_used", true
	case errors.Is(err, app.ErrCouponSignInRequired):
		return "That code is for Daily Grind members. Sign in to use it.", "sign_in_required", true
	case errors.Is(err, app.ErrCouponSubscribersOnly):
		return "That code is for Daily Grind members, on orders placed from their own account.", "subscribers_only", true
	case errors.Is(err, app.ErrCouponSignupOnly):
		return "That code is for new Daily Grind subscriptions. Use it when you sign up.", "signup_only", true
	case errors.Is(err, app.ErrCouponOneTimeOnly):
		return "That code can't be used on a subscription.", "one_time_only", true
	case errors.Is(err, app.ErrCouponNewSubscribersOnly):
		return "That code is for new Daily Grind members. This email already has a subscription with us.", "new_subscribers_only", true
	case errors.Is(err, app.ErrCouponOwnCode):
		return "That's your own referral code. Share it with a friend: it's for their first order.", "own_code", true
	case errors.Is(err, app.ErrCouponUsedByCustomer):
		return "You've already used that code. It's good for one order per customer.", "used_by_customer", true
	case errors.Is(err, app.ErrDiscountNotActive), errors.Is(err, app.ErrDiscountNotFound):
		return "That code is no longer active.", "not_active", true
	case errors.Is(err, app.ErrDiscountNotStarted):
		return "That code isn't active yet.", "not_started", true
	case errors.Is(err, app.ErrDiscountExpired):
		return "That code has expired.", "expired", true
	case errors.Is(err, app.ErrMinimumOrderNotMet):
		return "Your order doesn't meet the minimum for that code.", "minimum_not_met", true
	default:
		return "", "", false
	}
}

// failCheckout answers a checkout endpoint whose order could not be placed, and
// records why, with one rule for both endpoints.
//
// The status comes from respond.go's mapping rather than from a branch here.
// Both endpoints used to answer everything except ErrCouponAlreadyUsed with a
// 500, so every other sentinel PlaceOrder can return was reported to the client
// as a fault although mapError had a status for it — and the next one added
// would have been treated the same way. Adding a case per sentinel in two
// handlers is how that happened; there is one place now and no cases.
//
// Two of them actually change what a client sees, because those are the two
// PlaceOrder raises that a request can reach: ErrAddressNotFound becomes 404 and
// ErrPriceMoved becomes 409. ErrPricingUnavailable and ErrRecipesUnavailable are
// mapped to 503 and still unreachable here — both are raised in phase 1, which
// keeps a per-sentinel switch of its own whose default is a 500. That switch is
// the same shape as the one this replaced, and it is where those two live; it is
// the remaining half of this job rather than something this covers.
//
// The metric follows the mapped status rather than the sentinel, so a refused
// order stops counting as an internal error — the "checkout failed" panel was
// reading a shopper being told their price moved as the service breaking, which
// is the kind of alert that gets muted. ErrPriceMoved gets a label of its own
// because its rate says something different from the rest: it measures catalog
// churn against in-flight checkouts, not shoppers mis-filling a form, and
// burying it in validation_error would hide it just as thoroughly as
// internal_error did.
func (d *Deps) failCheckout(w http.ResponseWriter, r *http.Request, channel string, err error) {
	status, _ := mapError(err)
	reason := "validation_error"
	switch {
	case status >= http.StatusInternalServerError:
		reason = "internal_error"
	case errors.Is(err, app.ErrPriceMoved):
		reason = "price_moved"
	}
	d.Metrics.CheckoutFailed.WithLabelValues(channel, reason).Inc()
	// Error records the error against the request line with the status it mapped
	// to, which decides the level: a 5xx is logged as a failure. A 4xx is logged
	// as ordinary traffic and carries no error field, so the diagnostic for a
	// refusal is the caller's own log line rather than this one.
	Error(w, r, err)
}

// shippingDisplayLabel returns the customer-facing descriptor for a computed
// shipping line. The chosen method (set when the customer picked pickup vs
// delivery for a local zip) drives the wording so the receipt and confirmation
// page match the choice. Returns "" when the default "Shipping" label is
// sufficient.
func shippingDisplayLabel(cfg *domain.ShippingConfig, shippingCents int, shipToZip string, method *domain.ShippingMethod) string {
	if cfg == nil {
		return ""
	}
	if shippingCents > 0 {
		return ""
	}
	if method != nil {
		switch *method {
		case domain.ShippingMethodPickup:
			return "Free pickup at the shop"
		case domain.ShippingMethodLocalDelivery:
			return "Free local delivery"
		case domain.ShippingMethodShipped:
			// Reached only when shippingCents == 0: the order cleared the
			// free-shipping threshold or its coupon waives shipping.
			return "Free shipping"
		}
	}
	if cfg.IsLocal(shipToZip) {
		// Local zip but no method recorded — fall back to the more specific
		// label so the receipt still reads correctly. Only happens when
		// neither pickup nor delivery was offered (both toggles off).
		return "Free local delivery"
	}
	return "Free shipping"
}

// resolveLocalMethod picks the shipping method to stamp on a retail order.
// Priority: explicit client choice, then the customer's saved preference, then
// the first eligible local option. A non-local address (eligible empty) resolves
// to "shipped".
//
// It used to return nil there, which left shipping_method NULL — a second
// spelling of "shipped" that every read site had to remember, and that some
// forgot. Migration 086 backfilled those rows and made the column NOT NULL;
// this is the write side of the same change, so no new NULL-equivalents are
// created. Still returns a pointer because the caller distinguishes "resolved"
// from "not applicable" (wholesale takes a different path).
//
// A local customer (eligible set non-empty) may still choose to have the order
// mailed: "shipped" is always an honored choice even though it never appears in
// the eligible local set, so it's checked explicitly. Local method requests and
// preferences are validated against the eligible set; an ineligible one falls
// through to the default.
func resolveLocalMethod(eligible []domain.ShippingMethod, requested string, preference *domain.ShippingMethod) *domain.ShippingMethod {
	shippedOnly := domain.ShippingMethodShipped
	if len(eligible) == 0 {
		return &shippedOnly
	}
	contains := func(s domain.ShippingMethod) bool {
		for _, m := range eligible {
			if m == s {
				return true
			}
		}
		return false
	}
	shipped := domain.ShippingMethodShipped
	if requested == string(domain.ShippingMethodShipped) {
		return &shipped
	}
	if requested != "" {
		m := domain.ShippingMethod(requested)
		if contains(m) {
			return &m
		}
	}
	if preference != nil {
		if *preference == domain.ShippingMethodShipped {
			return &shipped
		}
		if contains(*preference) {
			m := *preference
			return &m
		}
	}
	first := eligible[0]
	return &first
}

// handleCheckoutConfirm transitions the pre-created order to confirmed when
// payment has succeeded. The order itself was created in the PI handler; this
// endpoint only drives the state transition. It accepts both `succeeded` and
// `processing` PI statuses — for async methods (Klarna), `processing` is
// expected and the webhook will finalize the order shortly after. Idempotent:
// safe to call multiple times for the same PI (returns the existing order).
func (d *Deps) handleCheckoutConfirm(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.FromContext(ctx)
	checkoutStart := time.Now()

	var req checkoutConfirmRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	// Verify the payment intent's status (external call — outside transaction)
	pi, err := d.PaymentProvider.GetPaymentIntent(ctx, req.PaymentIntentID)
	if err != nil {
		logger.Error("get payment intent", "error", err)
		recordRequestError(r.Context(), err, http.StatusInternalServerError)
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to verify payment"})
		return
	}

	var resp checkoutConfirmResponse
	// Set when a payment arrived for an order that was already cancelled.
	var paidCancelled *domain.Order

	switch pi.Status {
	case payments.PaymentIntentStatusSucceeded:
		// Sync (card) path: drive the order forward now.
		err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			order, _, txErr := d.CheckoutService.ConfirmCheckoutPayment(ctx, tx, req.PaymentIntentID, app.Actor{
				Type: domain.AuditActorTypeSystem,
				Name: "checkout_confirm",
			})
			if txErr != nil {
				return txErr
			}
			// ConfirmCheckoutPayment never resurrects a cancelled order and
			// reports that as "not transitioned" with the order. The money has
			// moved, so this must not look like success. Nothing was written.
			if app.PaymentArrivedAfterCancel(order) {
				paidCancelled = order
				return app.ErrPaymentOnCancelledOrder
			}
			if txErr := d.queueNewsletterSubscribe(ctx, tx, pi, order); txErr != nil {
				return txErr
			}
			resp.OrderID = order.ID.String()
			resp.OrderNumber = order.Number
			resp.Redirect = "/order/confirmed?number=" + order.Number
			return nil
		})
	case payments.PaymentIntentStatusProcessing:
		// Async (Klarna/BNPL) path: order stays in pending+awaiting; the
		// payment_intent.succeeded webhook will finalize it. Return the
		// confirmation redirect immediately so the customer's browser can
		// land on the confirmation page; that page is tolerant of orders
		// still in flight.
		err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			// scoping: guest checkout has no customerID to scope by; the Stripe
			// PaymentIntent ID is a server-issued secret the buyer's browser
			// just received, so it acts as the ownership token here.
			order, txErr := d.OrderService.GetOrderByStripePaymentIntentIDAsStaff(ctx, tx, req.PaymentIntentID)
			if txErr != nil {
				return fmt.Errorf("get order for processing pi: %w", txErr)
			}
			if app.PaymentArrivedAfterCancel(order) {
				paidCancelled = order
				return app.ErrPaymentOnCancelledOrder
			}
			if txErr := d.queueNewsletterSubscribe(ctx, tx, pi, order); txErr != nil {
				return txErr
			}
			resp.OrderID = order.ID.String()
			resp.OrderNumber = order.Number
			resp.Redirect = "/order/confirmed?number=" + order.Number
			return nil
		})
	default:
		d.Metrics.CheckoutFailed.WithLabelValues("retail", "payment_failed").Inc()
		d.Metrics.CheckoutDuration.WithLabelValues("retail").Observe(time.Since(checkoutStart).Seconds())
		JSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "payment has not succeeded"})
		return
	}

	if errors.Is(err, app.ErrPaymentOnCancelledOrder) {
		d.Metrics.CheckoutDuration.WithLabelValues("retail").Observe(time.Since(checkoutStart).Seconds())
		d.respondPaymentOnCancelledOrder(w, r, "retail", paidCancelled, req.PaymentIntentID)
		return
	}
	if err != nil {
		logger.Error("checkout confirm", "error", err, "payment_intent_id", req.PaymentIntentID)
		reason := classifyCheckoutError(err)
		d.Metrics.CheckoutFailed.WithLabelValues("retail", reason).Inc()
		d.Metrics.CheckoutDuration.WithLabelValues("retail").Observe(time.Since(checkoutStart).Seconds())
		recordRequestError(r.Context(), err, http.StatusInternalServerError)
		JSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to confirm order"})
		return
	}

	d.Metrics.CheckoutCompleted.WithLabelValues("retail").Inc()
	d.Metrics.CheckoutDuration.WithLabelValues("retail").Observe(time.Since(checkoutStart).Seconds())

	// Clear cart cookie regardless of sync/async — the cart row was deleted
	// inside ConfirmCheckoutPayment for sync, or will be by the webhook for
	// async. Either way the customer's session cart cookie should drop.
	http.SetCookie(w, &http.Cookie{
		Name:   cartCookieName,
		Value:  "",
		Path:   "/",
		MaxAge: -1,
	})

	// Mark this browser as the buyer, so /order/confirmed can render the GA4
	// purchase payload and the buyer-only parts without showing them to
	// anyone who knows or guesses an order number.
	if orderID, perr := uuid.Parse(resp.OrderID); perr == nil {
		d.setConfirmationCookies(w, orderID, resp.OrderNumber)
	}

	JSON(w, http.StatusOK, resp)
}

// paymentNeedsAttentionCode is the code the checkout UI keys on to show the
// "payment received, order needs attention" message instead of a payment form.
const paymentNeedsAttentionCode = "payment_needs_attention"

// respondPaymentOnCancelledOrder answers a confirm call whose payment has been
// taken for an order that was cancelled first (an old checkout tab paid after
// the abandoned-order sweep ran, or staff cancelled it). It is not a success:
// no confirmation redirect, no confirmation cookies, no cart cookie cleared,
// no newsletter queued, not counted as completed. The shopper is told the
// payment arrived and who to write to; the log line carries the ids someone
// needs to find the charge. It does not refund: that is a decision for the
// merchant, not for a request handler.
func (d *Deps) respondPaymentOnCancelledOrder(w http.ResponseWriter, r *http.Request, channel string, order *domain.Order, intentID string) {
	logger := logging.FromContext(r.Context())
	args := []any{"payment_intent_id", intentID, "channel", channel}
	if order != nil {
		args = append(args, "order_id", order.ID, "order_number", order.Number)
	}
	logger.ErrorContext(r.Context(), "payment succeeded for a cancelled order; needs manual refund or recovery", args...)
	d.Metrics.CheckoutFailed.WithLabelValues(channel, "payment_on_cancelled_order").Inc()
	JSON(w, http.StatusConflict, map[string]string{
		"error": app.ErrPaymentOnCancelledOrder.Error(),
		"code":  paymentNeedsAttentionCode,
	})
}

// marketingOptInKey is the PaymentIntent metadata key that carries checkout's
// marketing-email box from the intent to the confirmation.
const marketingOptInKey = "marketing_opt_in"

// queueNewsletterSubscribe queues the listmonk subscribe for a confirmed
// order whose customer left the marketing box checked, in the confirming
// transaction. Unique by order, so a repeated confirm queues nothing more.
func (d *Deps) queueNewsletterSubscribe(ctx context.Context, tx pgx.Tx, pi *payments.PaymentIntent, order *domain.Order) error {
	if pi.Metadata[marketingOptInKey] != "true" || order.CustomerID == nil {
		return nil
	}
	if _, err := d.RiverClient.InsertTx(ctx, tx, jobs.NewsletterSubscribeArgs{
		CustomerID: *order.CustomerID,
		OrderID:    order.ID,
	}, jobs.NewsletterSubscribeInsertOpts()); err != nil {
		return fmt.Errorf("queue newsletter subscribe: %w", err)
	}
	return nil
}

// handleOrderConfirmed renders a server-side order confirmation page.
// This is the redirect target after the Svelte checkout completes, so the
// confirmation survives a page refresh.
//
// When the rr_last_order cookie matches the URL `?number=` param, and the
// signed rr_confirm_view token names the same order, the page loads the
// order's line items + totals and embeds them so the client can fire a GA4
// `purchase` event. The cookie expires in 10 min and is cleared after
// one read so refreshes don't double-fire.
func (d *Deps) handleOrderConfirmed(w http.ResponseWriter, r *http.Request) {
	logger := logging.FromContext(r.Context())
	orderNumber := r.URL.Query().Get("number")
	if orderNumber == "" {
		http.Redirect(w, r, "/catalog", http.StatusSeeOther)
		return
	}

	props := storefront.OrderConfirmedProps{
		OrderNumber: orderNumber,
		CartCount:   0, // Cart was just cleared
		Buyer:       d.confirmationBuyerView(r.Context(), r, orderNumber),
	}

	cookieFound := false
	cookieMatches := false
	cookieValue := ""
	if c, err := r.Cookie(lastOrderCookieName); err == nil {
		cookieFound = true
		cookieValue = c.Value
		// rr_last_order holds a plain order number anyone can set, so it
		// alone must not unlock the order's items and totals: the signed
		// view token has to name the same order.
		cookieMatches = c.Value == orderNumber && d.confirmViewIsFor(r.Context(), r, orderNumber)
	}

	analyticsLoaded := false
	itemsCount := 0
	if cookieMatches {
		if analytics, loadErr := d.loadOrderAnalytics(r.Context(), orderNumber); loadErr == nil {
			props.Analytics = analytics
			analyticsLoaded = true
			itemsCount = len(analytics.Items)
			http.SetCookie(w, &http.Cookie{
				Name:   lastOrderCookieName,
				Value:  "",
				Path:   "/",
				MaxAge: -1,
			})
		} else {
			logger.Warn("order analytics load failed", "error", loadErr, "order_number", orderNumber)
		}
	}

	// Tracing for the GA purchase event: which confirmations had a usable
	// last-order cookie. Debug, not Info — it fires on every confirmation and
	// repeats fields the request line already carries.
	logger.Debug("order confirmation rendered",
		"order_number", orderNumber,
		"cookie_found", cookieFound,
		"cookie_value", cookieValue,
		"cookie_matches", cookieMatches,
		"analytics_loaded", analyticsLoaded,
		"items_count", itemsCount,
		"is_htmx", IsHTMX(r),
		"user_agent", r.Header.Get("User-Agent"),
		"referer", r.Header.Get("Referer"),
	)

	if IsHTMX(r) {
		storefront.OrderConfirmedContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.OrderConfirmedPage(props).Render(r.Context(), w) //nolint:errcheck
}

// loadOrderAnalytics builds the GA4 purchase payload for a confirmed order.
// Resolves variants → products so each line item carries title + SKU + category.
func (d *Deps) loadOrderAnalytics(ctx context.Context, orderNumber string) (*storefront.OrderConfirmedAnalytics, error) {
	var analytics storefront.OrderConfirmedAnalytics

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		// scoping: guest-safe by design — callers gate access: handleOrderConfirmed
		// on the single-use rr_last_order cookie, handleSubscribeConfirm on the
		// buyer's Stripe PaymentIntent id (as retail checkout confirm does).
		order, txErr := d.OrderService.GetOrderByNumberAsStaff(ctx, tx, orderNumber)
		if txErr != nil {
			return fmt.Errorf("get order: %w", txErr)
		}
		lineItems, txErr := d.OrderService.ListLineItems(ctx, tx, order.ID)
		if txErr != nil {
			return fmt.Errorf("list line items: %w", txErr)
		}

		productCache := map[uuid.UUID]*domain.Product{}
		taxonCache := map[uuid.UUID]string{}
		items := make([]storefront.OrderConfirmedItem, 0, len(lineItems))
		for _, li := range lineItems {
			variant, vErr := d.CatalogService.GetVariant(ctx, tx, li.VariantID)
			if vErr != nil {
				return fmt.Errorf("get variant %s: %w", li.VariantID, vErr)
			}
			product, ok := productCache[variant.ProductID]
			if !ok {
				product, vErr = d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
				if vErr != nil {
					return fmt.Errorf("get product %s: %w", variant.ProductID, vErr)
				}
				productCache[variant.ProductID] = product
			}
			category, ok := taxonCache[product.TaxonID]
			if !ok {
				if taxon, tErr := d.CatalogService.GetTaxon(ctx, tx, product.TaxonID); tErr == nil {
					category = taxon.Name
				}
				taxonCache[product.TaxonID] = category
			}
			items = append(items, storefront.OrderConfirmedItem{
				ItemID:       product.ID.String(),
				ItemName:     product.Title,
				ItemVariant:  variant.SKU,
				ItemCategory: category,
				PriceCents:   li.UnitPrice,
				Quantity:     li.Quantity,
			})
		}

		analytics.TransactionID = order.Number
		analytics.Currency = order.CurrencyCode
		// The value the ads are judged on is what the coffee sold for: the
		// subtotal after the discount, without tax and shipping (ads-launch
		// spec, tracking step 14).
		analytics.ValueCents = order.Subtotal - order.DiscountTotal
		analytics.OrderType = "one_time"
		if app.IsSubscriptionSignupOrder(order.Metadata) {
			analytics.OrderType = "subscription"
		}
		analytics.TaxCents = order.TaxTotal
		analytics.ShippingCents = order.ShippingTotal
		analytics.Items = items

		// The code the order was placed with, which is also what it was
		// discounted by — including when a capture race lost the redemption,
		// since the discount stood. A failed lookup costs only this field:
		// the purchase event matters more than its coupon.
		if coupon, cErr := d.DiscountService.GetCouponCodeForOrder(ctx, tx, order); cErr != nil {
			logging.FromContext(ctx).Warn("order analytics: coupon lookup", "error", cErr, "order_number", orderNumber)
		} else if coupon != nil {
			analytics.Coupon = coupon.Code
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &analytics, nil
}

// appliedCouponDiscount returns the discount a cart's applied coupon is worth
// against subtotal, and the coupon for display, by the same rules as the
// payment intent (CheckoutService.CheckAppliedCoupon). The signed-in shopper,
// if any, is the customer: a code they have already used, or a members-only
// code they cannot use, is not shown as applied. A missing or no-longer-valid
// coupon is worth 0 and returns nil — this feeds display only, so lookup
// failures are swallowed rather than failing the page.
func (d *Deps) appliedCouponDiscount(ctx context.Context, tx pgx.Tx, couponCodeID *uuid.UUID, subtotal int) (int, *checkoutCartCoupon) {
	if couponCodeID == nil {
		return 0, nil
	}
	var use app.CouponUse
	if customer, ok := auth.CustomerFromContext(ctx); ok {
		use.CustomerID = &customer.ID
		use.SignedInCustomerID = &customer.ID
	}
	discount, cc, err := d.CheckoutService.CheckAppliedCoupon(ctx, tx, *couponCodeID, subtotal, use)
	if err != nil {
		return 0, nil
	}
	return discount.AmountOff(subtotal), &checkoutCartCoupon{Code: cc.Code, Name: discount.Name, FreeShipping: discount.FreeShipping}
}

func ptrToString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// addressShippable reports whether an address carries every field checkout
// needs to price the order: a street line, city, state, and ZIP. A returning
// customer can have an older address row missing one of these, and tax/shipping
// fail unhelpfully without them — we'd rather send the buyer back to fix it.
func addressShippable(a *domain.Address) bool {
	if a == nil {
		return false
	}
	return strings.TrimSpace(a.Line1) != "" &&
		strings.TrimSpace(a.City) != "" &&
		strings.TrimSpace(a.State) != "" &&
		strings.TrimSpace(a.PostalCode) != ""
}

// classifyCheckoutError maps checkout errors to failure_reason metric labels.
//
// Confirm-path errors only: its one caller is handleCheckoutConfirm, which
// reaches GetPaymentIntent, ConfirmCheckoutPayment and an order read. A coupon
// refusal cannot arrive here — every one comes from ApplyCoupon or
// CheckAppliedCoupon (the code lookup, then the rules in checkCoupon), directly
// or through PlaceOrder, none on this path — so there is no coupon label. The
// placement paths label their own refusals.
func classifyCheckoutError(err error) string {
	switch {
	case errors.Is(err, app.ErrPaymentFailed):
		return "payment_failed"
	case errors.Is(err, app.ErrPaymentAmountMismatch):
		return "payment_amount_mismatch"
	case errors.Is(err, app.ErrInsufficientStock):
		return "inventory_unavailable"
	case errors.Is(err, app.ErrCartEmpty):
		return "validation_error"
	default:
		return "internal_error"
	}
}
