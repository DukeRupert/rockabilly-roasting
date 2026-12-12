package web

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

// The confirmation page is public by order number, so anything personal on
// it — the buyer's email, their referral link, the "where did you hear about
// us" question — shows only to the browser that paid. That browser gets
// confirmViewCookieName, a signed token naming the order, on the response to
// its own payment. It is never put in a URL or an email.
const confirmViewCookieName = "rr_confirm_view"

// setConfirmationCookies marks this browser as the buyer of the order: the
// short GA4 cookie the page already used, and the day-long view token.
func (d *Deps) setConfirmationCookies(w http.ResponseWriter, orderID uuid.UUID, number string) {
	http.SetCookie(w, &http.Cookie{
		Name:     lastOrderCookieName,
		Value:    number,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	if d.OrderActionSigner == nil {
		return
	}
	token := d.OrderActionSigner.SignFor(auth.OrderActionViewConfirmation, orderID, time.Now(), auth.ConfirmationViewTTL)
	if token == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     confirmViewCookieName,
		Value:    token,
		Path:     "/order",
		MaxAge:   int(auth.ConfirmationViewTTL.Seconds()),
		HttpOnly: true,
		Secure:   d.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

// confirmViewOrderID is the order this browser paid for, or uuid.Nil.
func (d *Deps) confirmViewOrderID(r *http.Request) uuid.UUID {
	c, err := r.Cookie(confirmViewCookieName)
	if err != nil || d.OrderActionSigner == nil {
		return uuid.Nil
	}
	id, err := d.OrderActionSigner.Verify(c.Value, auth.OrderActionViewConfirmation, time.Now())
	if err != nil {
		return uuid.Nil
	}
	return id
}

// confirmViewIsFor reports whether this browser's view token names the order
// with this number: the proof that it paid for it.
func (d *Deps) confirmViewIsFor(ctx context.Context, r *http.Request, number string) bool {
	id := d.confirmViewOrderID(r)
	if id == uuid.Nil {
		return false
	}
	match := false
	_ = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		order, err := d.OrderService.GetOrderByNumberAsStaff(ctx, tx, number)
		if err != nil {
			return err
		}
		match = order.ID == id
		return nil
	})
	return match
}

// confirmationBuyerView fills the buyer-only parts of the confirmation page.
// Nil when this browser didn't pay for the order. Best-effort: a failure
// costs the personal parts, never the page.
func (d *Deps) confirmationBuyerView(ctx context.Context, r *http.Request, number string) *storefront.OrderConfirmedBuyer {
	orderID := d.confirmViewOrderID(r)
	if orderID == uuid.Nil {
		return nil
	}
	logger := logging.FromContext(ctx)
	var view *storefront.OrderConfirmedBuyer
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		order, err := d.OrderService.GetOrderAsStaff(ctx, tx, orderID)
		if err != nil {
			return err
		}
		// The token names an order ID; the URL names a number. Both must be
		// the same order, or the URL is someone else's.
		if order.Number != number || order.CustomerID == nil {
			return nil
		}
		customer, err := d.CustomerService.GetCustomer(ctx, tx, *order.CustomerID)
		if err != nil {
			return err
		}
		answer, err := d.OrderService.HeardAbout(ctx, tx, order.ID)
		if err != nil {
			return err
		}
		view = &storefront.OrderConfirmedBuyer{
			Email:      customer.Email,
			HeardAbout: answer,
			Local:      localRunDay(order),
		}
		// The referral block is for new members: a subscription signup.
		if !app.IsSubscriptionSignupOrder(order.Metadata) {
			return nil
		}
		code, offer, err := d.DiscountService.MemberReferralCode(ctx, tx, customer)
		if err != nil || code == nil {
			return err
		}
		view.Referral = &storefront.OrderConfirmedReferral{
			Link:  d.referralLink(code.Code),
			Offer: referralOfferLabel(offer),
		}
		return nil
	})
	if err != nil {
		logger.WarnContext(ctx, "order confirmation buyer view", "error", err, "order_number", number)
		return nil
	}
	return view
}

// referralLink is a member's share link: the Daily Grind page with their code.
func (d *Deps) referralLink(code string) string {
	return d.BaseURL + "/subscriptions?" + promoParam + "=" + url.QueryEscape(code)
}

// localRunDay is the weekday a local-delivery order rides the van, "" for
// every other order.
func localRunDay(o *domain.Order) string {
	if o.ShippingMethod != domain.ShippingMethodLocalDelivery || o.ScheduledDeliveryDate == nil {
		return ""
	}
	// A date column: midnight UTC, read as a calendar day, never zone-converted.
	return o.ScheduledDeliveryDate.UTC().Weekday().String()
}

// handleOrderHeardAbout records a chip tap from the confirmation page. Only
// the buyer's browser can answer, for its own order. htmx swaps the chip row
// for the thank-you line.
func (d *Deps) handleOrderHeardAbout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orderID := d.confirmViewOrderID(r)
	if orderID == uuid.Nil {
		Error(w, r, app.ErrOrderNotFound)
		return
	}
	answer := domain.HeardAbout(r.PostFormValue("heard_about"))
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.OrderService.RecordHeardAbout(ctx, tx, orderID, answer)
	})
	if err != nil {
		Error(w, r, err) // records the error on the request log line
		return
	}
	storefront.OrderConfirmedHeardAboutThanks(answer).Render(ctx, w) //nolint:errcheck
}
