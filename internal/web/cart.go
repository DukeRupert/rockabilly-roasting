package web

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	mediapkg "github.com/dukerupert/hiri/internal/platform/media"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

// freeShippingHint returns customer-facing messaging nudging the shopper toward
// the free-shipping threshold, or "" if no threshold is set. qualifyingCents is
// the subtotal after any applied coupon, matching what checkout prices
// shipping on. The cart page doesn't itemize the coupon, so when one applies
// the copy says so; otherwise "$54 subtotal, $6.80 away" reads as an error.
func freeShippingHint(cfg *domain.ShippingConfig, qualifyingCents int, couponApplied bool) string {
	if cfg == nil {
		return ""
	}
	remaining, ok := cfg.FreeShippingRemaining(qualifyingCents)
	if !ok {
		return ""
	}
	if remaining == 0 {
		return "Order up! Shipping's on the house."
	}
	if couponApplied {
		return fmt.Sprintf("You're $%.2f away from free shipping after your coupon.", float64(remaining)/100)
	}
	return fmt.Sprintf("You're $%.2f away from free shipping.", float64(remaining)/100)
}

// cartShippingMeter is the cart's free-shipping meter, or nil when there is
// nothing to show: no threshold set and no coupon that ships free. It
// measures qualifyingCents, the subtotal after any coupon, as the hint does,
// and carries the hint as its words. A coupon that ships free fills the bar.
func cartShippingMeter(cfg *domain.ShippingConfig, qualifyingCents int, couponApplied, couponShipsFree bool) *storefront.ShippingMeter {
	if couponShipsFree {
		return &storefront.ShippingMeter{TowardCents: qualifyingCents, Hint: "Your coupon ships this order free."}
	}
	if cfg == nil || cfg.FreeShippingThreshold == nil {
		return nil
	}
	return &storefront.ShippingMeter{
		ThresholdCents: *cfg.FreeShippingThreshold,
		TowardCents:    qualifyingCents,
		Hint:           freeShippingHint(cfg, qualifyingCents, couponApplied),
	}
}

const cartCookieName = "cart_id"

// lastOrderCookieName carries the just-placed order number from the checkout
// confirm endpoint to /order/confirmed. Used to authorize embedding line-item
// + total data into the page for the GA4 `purchase` event so a refresh, or a
// stranger guessing an order number, doesn't leak order details.
const lastOrderCookieName = "rr_last_order"

// getCartID reads the cart ID from the cookie. Returns nil if not set.
func getCartID(r *http.Request) *uuid.UUID {
	c, err := r.Cookie(cartCookieName)
	if err != nil {
		return nil
	}
	id, err := uuid.Parse(c.Value)
	if err != nil {
		return nil
	}
	return &id
}

// setCartCookie writes the cart ID cookie.
func setCartCookie(w http.ResponseWriter, cartID uuid.UUID) {
	http.SetCookie(w, &http.Cookie{
		Name:     cartCookieName,
		Value:    cartID.String(),
		Path:     "/",
		MaxAge:   30 * 24 * 60 * 60, // 30 days
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// handleCartAdd adds a variant to the cart.
func (d *Deps) handleCartAdd(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	variantID, err := uuid.Parse(r.FormValue("variant_id"))
	if err != nil {
		http.Error(w, "invalid variant", http.StatusBadRequest)
		return
	}

	quantity := 1
	if q, err := strconv.Atoi(r.FormValue("quantity")); err == nil && q > 0 {
		quantity = q
	}

	cartID := getCartID(r)

	var resultCartID uuid.UUID
	var itemCount int

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		cart, txErr := d.CartService.GetOrCreateCart(ctx, tx, cartID)
		if txErr != nil {
			return txErr
		}
		resultCartID = cart.ID

		_, txErr = d.CartService.AddItem(ctx, tx, cart.ID, variantID, quantity)
		if txErr != nil {
			return txErr
		}

		itemCount, txErr = d.CartService.GetItemCount(ctx, tx, cart.ID)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	setCartCookie(w, resultCartID)

	if IsHTMX(r) {
		// Return the updated cart count badge for the header
		storefront.CartBadge(itemCount).Render(ctx, w) //nolint:errcheck
		return
	}
	http.Redirect(w, r, "/cart", http.StatusSeeOther)
}

// handleCartView renders the cart page.
func (d *Deps) handleCartView(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	cartID := getCartID(r)
	if cartID == nil {
		props := storefront.CartPageProps{}
		if IsHTMX(r) {
			storefront.CartContent(props).Render(ctx, w) //nolint:errcheck
			storefront.CartBadge(0).Render(ctx, w)       //nolint:errcheck
			return
		}
		storefront.CartPage(props).Render(ctx, w) //nolint:errcheck
		return
	}

	var items []storefront.CartItemDisplay
	var subtotal, discountCents int
	var coupon *checkoutCartCoupon
	var shippingConfig *domain.ShippingConfig

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		cartItems, txErr := d.CartService.ListItems(ctx, tx, *cartID)
		if txErr != nil {
			return txErr
		}

		for _, ci := range cartItems {
			// Look up variant info for display
			variant, vErr := d.CatalogService.GetVariant(ctx, tx, ci.VariantID)
			if vErr != nil {
				return vErr
			}

			// Get product for title
			product, pErr := d.CatalogService.GetProduct(ctx, tx, variant.ProductID)
			if pErr != nil {
				return pErr
			}

			// Human-readable variant ("Whole Bean · 12oz") — the detail a
			// coffee buyer actually needs to verify, unlike the SKU.
			label, lErr := d.CatalogService.VariantLabel(ctx, tx, ci.VariantID)
			if lErr != nil {
				return lErr
			}

			thumbnailURL := ""
			if media, mErr := d.CatalogService.ListProductMedia(ctx, tx, product.ID); mErr != nil {
				return mErr
			} else if len(media) > 0 {
				thumbnailURL = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantThumbnail)
			}

			attrVals, aErr := d.AttributeService.ListProductAttributeValues(ctx, tx, product.ID)
			if aErr != nil {
				return aErr
			}

			lineTotal := ci.UnitPrice * ci.Quantity
			subtotal += lineTotal

			items = append(items, storefront.CartItemDisplay{
				ItemID:       ci.ID,
				VariantID:    ci.VariantID,
				ProductTitle: product.Title,
				ProductSlug:  product.Slug,
				VariantLabel: label,
				Coffee:       buildCoffeeAttrs(attrVals),
				ThumbnailURL: thumbnailURL,
				SKU:          variant.SKU,
				Quantity:     ci.Quantity,
				UnitPrice:    ci.UnitPrice,
				LineTotal:    lineTotal,
			})
		}

		// A coupon applied at checkout lowers the subtotal shipping is priced
		// on, so the nudge must count it too. Display-only: a missing cart just
		// means no coupon.
		if cart, cErr := d.CartService.GetCart(ctx, tx, *cartID); cErr == nil {
			discountCents, coupon = d.appliedCouponDiscount(ctx, tx, cart.AppliedCouponCodeID, subtotal)
		}

		shippingConfig, txErr = d.CheckoutService.GetShippingConfig(ctx, tx)
		if txErr != nil {
			return txErr
		}
		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	// Cart count = sum of quantities across items
	cartCount := 0
	for _, item := range items {
		cartCount += item.Quantity
	}

	props := storefront.CartPageProps{
		CartID:    *cartID,
		Items:     items,
		Subtotal:  subtotal,
		CartCount: cartCount,
		FreeShipping: cartShippingMeter(shippingConfig, subtotal-discountCents, discountCents > 0,
			coupon != nil && coupon.FreeShipping),
	}
	if IsHTMX(r) {
		storefront.CartContent(props).Render(ctx, w)   //nolint:errcheck
		storefront.CartBadge(cartCount).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.CartPage(props).Render(ctx, w) //nolint:errcheck
}

// handleCartUpdateQuantity updates the quantity of a cart item.
func (d *Deps) handleCartUpdateQuantity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	cartID := getCartID(r)
	if cartID == nil {
		http.Error(w, "no cart", http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	itemID, err := uuid.Parse(r.FormValue("item_id"))
	if err != nil {
		http.Error(w, "invalid item", http.StatusBadRequest)
		return
	}

	quantity, err := strconv.Atoi(r.FormValue("quantity"))
	if err != nil || quantity < 1 {
		http.Error(w, "invalid quantity", http.StatusBadRequest)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, txErr := d.CartService.UpdateItemQuantity(ctx, tx, *cartID, itemID, quantity)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	// Re-render the cart page
	if IsHTMX(r) {
		d.handleCartView(w, r)
		return
	}
	http.Redirect(w, r, "/cart", http.StatusSeeOther)
}

// handleCartRemoveItem removes an item from the cart.
func (d *Deps) handleCartRemoveItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	cartID := getCartID(r)
	if cartID == nil {
		http.Error(w, "no cart", http.StatusBadRequest)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	itemID, err := uuid.Parse(r.FormValue("item_id"))
	if err != nil {
		http.Error(w, "invalid item", http.StatusBadRequest)
		return
	}

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.CartService.RemoveItem(ctx, tx, *cartID, itemID)
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	if IsHTMX(r) {
		// For remove, we need to update both the cart content and the badge
		d.handleCartView(w, r)
		return
	}
	http.Redirect(w, r, "/cart", http.StatusSeeOther)
}

// cartItemCountFromCookie is a helper to get the cart item count for header rendering.
func (d *Deps) cartItemCountFromCookie(r *http.Request) int {
	cartID := getCartID(r)
	if cartID == nil {
		return 0
	}
	var count int
	_ = store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
		var err error
		count, err = d.CartService.GetItemCount(r.Context(), tx, *cartID)
		return err
	})
	return count
}

// renderCartBadge writes the cart badge partial with current count.
func (d *Deps) renderCartBadge(w http.ResponseWriter, r *http.Request) {
	count := d.cartItemCountFromCookie(r)
	storefront.CartBadge(count).Render(r.Context(), w) //nolint:errcheck
}

// handleCartCount returns just the cart badge (for htmx polling or OOB swaps).
func (d *Deps) handleCartCount(w http.ResponseWriter, r *http.Request) {
	d.renderCartBadge(w, r)
}

// cartOrderLines drops a cart line to what it is an order for — variant and
// quantity — so the checkout can ask CheckoutService.PriceLines what it
// costs. The cart's own stored price is deliberately not carried across: the
// service resolves it, and one resolver is the whole point.
func cartOrderLines(items []domain.CartItem) []app.OrderLine {
	lines := make([]app.OrderLine, len(items))
	for i, ci := range items {
		lines[i] = app.OrderLine{VariantID: ci.VariantID, Quantity: ci.Quantity}
	}
	return lines
}
