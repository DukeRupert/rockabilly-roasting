package web

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/logging"
)

// A promo link: any storefront page with ?promo=CODE, from the offer strip or
// an email. The code is held in a cookie until a checkout can use it — the
// cart checkout applies it, the subscribe page fills it in — so it survives
// the browsing between the link and the checkout.
//
// ?code=CODE works the same (the ads-launch spec's links use it). OAuth
// callbacks put their own ?code= on the URL, but the only one this app
// receives is QuickBooks', under /admin, which promoLinkPath never treats as a
// promo link.
const (
	promoParam      = "promo"
	promoParamAlias = "code"
	promoCookieName = "rr_promo"
	// offerLinkCookieName tells the page's analytics a code just arrived by
	// link, for GA4's offer_applied (source "link"). Readable by script,
	// short-lived, and cleared by the page once sent.
	offerLinkCookieName   = "rr_offer_link"
	offerLinkCookieMaxAge = 5 * 60
	// promoCookieMaxAge outlasts a holiday campaign without keeping a stale
	// code around into the next one.
	promoCookieMaxAge = 30 * 24 * 60 * 60
)

// normalizePromo returns the code as checkout stores it, or "" when it could
// not be a code. See domain.NormalizePromoCode.
func normalizePromo(raw string) string { return domain.NormalizePromoCode(raw) }

// capturePromoParam keeps a promo link's code and redirects to the same page
// without it, so the address bar, shared links and analytics see the clean
// URL. Only GETs on storefront pages: the admin, the APIs and webhooks never
// take a promo link.
//
// Any well-formed code is kept for checkout, which refuses a bad one once
// and forgets it. The analytics cookie (GA4's offer_applied, source "link")
// is set only when applies says the code would work for this shopper, so a
// made-up or ended code is never reported as applied.
func capturePromoParam(next http.Handler, applies func(r *http.Request, code string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || (!q.Has(promoParam) && !q.Has(promoParamAlias)) || !promoLinkPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		raw := q.Get(promoParam)
		if raw == "" {
			raw = q.Get(promoParamAlias)
		}
		if code := normalizePromo(raw); code != "" {
			http.SetCookie(w, &http.Cookie{
				Name:     promoCookieName,
				Value:    code,
				Path:     "/",
				MaxAge:   promoCookieMaxAge,
				HttpOnly: true,
				// Lax still sends it on the top-level navigation from an email.
				SameSite: http.SameSiteLaxMode,
			})
			if applies(r, code) {
				http.SetCookie(w, &http.Cookie{
					Name:     offerLinkCookieName,
					Value:    code,
					Path:     "/",
					MaxAge:   offerLinkCookieMaxAge,
					SameSite: http.SameSiteLaxMode,
				})
			}
		}
		q.Del(promoParam)
		q.Del(promoParamAlias)
		clean := *r.URL
		clean.RawQuery = q.Encode()
		// This runs before ServeMux cleans the path, so the redirect is built
		// from what the client sent. "//evil.example/" would be a
		// protocol-relative Location, and browsers treat "/\" the same way:
		// collapse the leading slashes so it can only ever name this site.
		clean.Path = "/" + strings.TrimLeft(r.URL.Path, "/\\")
		clean.RawPath = ""
		http.Redirect(w, r, clean.RequestURI(), http.StatusFound)
	})
}

func promoLinkPath(path string) bool {
	for _, prefix := range []string{"/admin", "/api/", "/webhooks/", "/static/"} {
		if strings.HasPrefix(path, prefix) {
			return false
		}
	}
	return true
}

// pendingPromo is the code a promo link left for checkout, or "".
func pendingPromo(r *http.Request) string {
	c, err := r.Cookie(promoCookieName)
	if err != nil {
		return ""
	}
	return normalizePromo(c.Value)
}

// clearPendingPromo forgets the promo link's code: a cart holds a code now,
// or checkout refused it in a way no checkout would accept (see
// app.CouponDeadEverywhere).
func clearPendingPromo(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     promoCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// pendingPromoFor is the promo link's code if this checkout should offer it:
// its discount works on this kind of order, or the code is unknown (offered,
// so checkout refuses it once and it is forgotten). A signup code is never
// put in the cart's code box, nor a cart code on the subscribe page — each
// would be refused there on every visit while it waits for the other.
// Best-effort: a failed lookup offers nothing.
func (d *Deps) pendingPromoFor(ctx context.Context, tx pgx.Tx, r *http.Request, kind domain.DiscountAppliesTo) string {
	code := pendingPromo(r)
	if code == "" {
		return ""
	}
	appliesTo, found, err := d.CheckoutService.CouponAppliesTo(ctx, tx, code)
	if err != nil {
		logging.FromContext(ctx).Warn("pending promo lookup", "error", err)
		return ""
	}
	if found && appliesTo != kind {
		return ""
	}
	return code
}
