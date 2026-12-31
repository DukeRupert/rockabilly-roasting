package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	sentryhttp "github.com/getsentry/sentry-go/http"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/build"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/platform/help"
	"github.com/dukerupert/hiri/internal/platform/media"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/newsletter"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/platform/quickbooks"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/platform/sessions"
	"github.com/dukerupert/hiri/internal/platform/turnstile"
	"github.com/riverqueue/river"
)

// Deps holds all dependencies needed by HTTP handlers.
//
// Handlers route through app services (or platform/* for infrastructure concerns).
// Direct *store.X references are not permitted here — if a handler needs access
// to data that isn't covered by an existing service, extend the service rather
// than reaching into the store.
type Deps struct {
	Pool                 *pgxpool.Pool
	Logger               *slog.Logger
	Metrics              *metrics.Registry
	Sessions             *sessions.Manager
	OrderService         *app.OrderService
	OrderRevisionService *app.OrderRevisionService
	OrderEntryService    *app.OrderEntryService
	CustomerService      *app.CustomerService
	CatalogService       *app.CatalogService
	CheckoutService      *app.CheckoutService
	FulfillmentService   *app.FulfillmentService
	DealersChoiceService *app.DealersChoiceService
	RouteService         *app.RouteService
	SubscriptionService  *app.SubscriptionService
	DiscountService      *app.DiscountService
	AuthService          *app.AuthService
	CustomerUserService  *app.CustomerUserService
	StaffService         *app.StaffService
	APITokenService      *app.APITokenService
	APIIdempotency       *app.APIIdempotencyService
	PricingService       *app.PricingService
	CartService          *app.CartService
	WholesaleService     *app.WholesaleService
	AnnouncementService  *app.AnnouncementService
	WhiteLabelService    *app.WhiteLabelService
	AttributeService     *app.AttributeService
	InvoiceService       *app.InvoiceService
	PriceListService     *app.PriceListService
	AuditQueryService    *app.AuditQueryService
	WebhookService       *app.WebhookService
	JobHealthService     *app.JobHealthService
	ModuleService        *app.ModuleService
	EquipmentService     *app.EquipmentService
	ServiceTicketService *app.ServiceTicketService
	ServicePlanService   *app.ServicePlanService
	ServiceNoticeService *app.ServiceNoticeService
	TechnicianService    *app.TechnicianService
	NameplateService     *app.NameplateService
	// DemoMode adds the controls a sales demo needs. cmd/server refuses to set
	// it against a database that is not named as a demo.
	DemoMode        bool
	AuditWriter     *audit.AuditWriter // for cross-boundary audit events (OAuth connect/disconnect); prefer recording through a service
	PaymentProvider payments.Provider
	RiverClient     *river.Client[pgx.Tx]
	Enqueuer        app.JobEnqueuer // shared job enqueuer; applies notification quiet hours (see jobs.Enqueuer)
	R2Client        *media.R2Client
	MediaConfig     *media.Config
	// QB resolves which Intuit app is configured — a database row now, so it
	// can change while the server runs — and is itself the quickbooks.Client
	// handlers call. It is never nil: an unconfigured deployment gets
	// quickbooks.ErrNotConfigured from each call rather than a nil check.
	QB                  *quickbooks.Provider
	ShippoWebhookSecret string // URL-path secret for inbound Shippo tracking webhooks; empty disables the endpoint
	HelpRegistry        *help.Registry
	RateLimiter         *ratelimit.Limiter
	TurnstileVerifier   *turnstile.Verifier // verifies Cloudflare Turnstile tokens; no-op when no secret configured
	TurnstileSiteKey    string              // public site key embedded in widget; empty disables widget
	// Newsletter posts footer signups to listmonk server-side, behind the
	// honeypot and rate limiter. No-op when LISTMONK_BASE_URL/LIST_UUID are unset.
	Newsletter    *newsletter.Client
	SecureCookies bool
	BaseURL       string // public site URL, e.g. "https://rockabillyroasting.com"
	// DailyGrindVideoBaseURL is where the Daily Grind page's hero video and
	// film are served (R2), ending in a slash. Empty leaves both off: the
	// page then shows the still and the film's words without a player.
	DailyGrindVideoBaseURL string
	Mailer                 email.Sender
	EmailFrom              string         // sender address for transactional emails
	StaffEmail             string         // staff notification recipient
	MerchantTZ             *time.Location // local timezone for day-bounded queries (e.g. "today's revenue")
	// ReminderScheduleNote is the human sentence describing when the weekly
	// wholesale order reminder fires, built from the same env config the
	// scheduler uses so the admin page can never drift from reality.
	ReminderScheduleNote string
	// UnsubscribeSigner verifies the signed opt-out links in reminder emails.
	// Never nil — an unconfigured signer rejects every token, and the reminder
	// omits the link rather than printing one that cannot be verified.
	UnsubscribeSigner *auth.UnsubscribeSigner
	// OrderActionSigner verifies the signed "switch to pickup" links in order
	// confirmation emails. Never nil — an unconfigured signer rejects every
	// token, and the confirmation email omits the offer rather than printing a
	// link that cannot be verified.
	OrderActionSigner *auth.OrderActionSigner
}

// MetricsMux returns a handler for the internal metrics listener.
func MetricsMux(reg *metrics.Registry) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg.Reg, promhttp.HandlerOpts{}))
	return mux
}

// healthPath is the liveness endpoint. Named because loggingMiddleware drops it
// to DEBUG: it is polled every few seconds and would otherwise dominate the logs.
const healthPath = "/health"

// NewRouter creates a new HTTP router with all routes and middleware registered.
func NewRouter(deps *Deps) http.Handler {
	mux := http.NewServeMux()

	// Health check — pings the database to verify connectivity.
	mux.HandleFunc("GET "+healthPath, func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Pool.Ping(r.Context()); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("db unhealthy")) //nolint:errcheck
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok")) //nolint:errcheck
	})

	// Reports the build stamped in via -ldflags (see platform/build), so a deploy
	// can be confirmed live with a curl. Falls back to "dev" for local builds.
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(build.Current()) //nolint:errcheck
	})

	// Prometheus metrics served on a separate internal listener (see MetricsMux).

	// Static assets
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler("internal/ui/assets")))

	// SEO files
	mux.HandleFunc("GET /robots.txt", deps.handleRobotsTxt)
	// Browsers ask for /favicon.ico at the root whatever the page says.
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFile(w, r, "internal/ui/assets/favicon.ico")
	})
	mux.HandleFunc("GET /sitemap.xml", deps.handleSitemapXML)

	// Legacy WooCommerce URL redirects (pre-cutover paths). Both trailing-
	// slash and bare forms are registered because WC always emitted a slash.
	mux.HandleFunc("GET /product/{slug}", deps.handleLegacyProductRedirect)
	mux.HandleFunc("GET /product/{slug}/{$}", deps.handleLegacyProductRedirect)
	mux.HandleFunc("GET /product-category/{slug}", deps.handleLegacyCatalogRedirect)
	mux.HandleFunc("GET /product-category/{slug}/{$}", deps.handleLegacyCatalogRedirect)
	mux.HandleFunc("GET /shop-merchandise", deps.handleLegacyCatalogRedirect)
	mux.HandleFunc("GET /shop-merchandise/{$}", deps.handleLegacyCatalogRedirect)
	mux.HandleFunc("GET /rhythm-and-brews", deps.handleLegacyCatalogRedirect)
	mux.HandleFunc("GET /rhythm-and-brews/{$}", deps.handleLegacyCatalogRedirect)

	// Storefront routes
	mux.HandleFunc("GET /{$}", deps.handleStorefrontHome)
	mux.HandleFunc("GET /catalog", deps.handleStorefrontCatalog)
	mux.HandleFunc("GET /catalog/{slug}", deps.handleStorefrontProduct)
	mux.HandleFunc("GET /about", deps.handleAboutPage)
	contactIPLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.ContactIPLimit, ratelimit.ContactWindow, func(r *http.Request) string {
		return ratelimit.ContactIPKey(ratelimit.ClientIP(r))
	})
	mux.Handle("POST /about/contact", contactIPLimit(http.HandlerFunc(deps.handleContactSubmit)))
	mux.HandleFunc("GET /wholesale", deps.handleWholesaleLandingPage)
	// Email opt-out. Public and token-authenticated — no session, because the
	// whole point is that it works from an inbox. GET only renders a
	// confirmation (inbox scanners fetch every link); POST is what acts, and
	// also serves RFC 8058 one-click from Gmail/Apple. See web/unsubscribe.go.
	mux.HandleFunc("GET /wholesale/unsubscribe", deps.handleUnsubscribePage)
	mux.HandleFunc("POST /wholesale/unsubscribe", deps.handleUnsubscribe)
	// Same handlers on a channel-neutral path. Announcements reach retail
	// customers, who have no wholesale account and should not be sent to a
	// /wholesale/ URL to opt out. The old path stays live forever — unsubscribe
	// links sit in inboxes indefinitely, and the token itself says which
	// subscription it governs, so both paths can serve either.
	mux.HandleFunc("GET /unsubscribe", deps.handleUnsubscribePage)
	mux.HandleFunc("POST /unsubscribe", deps.handleUnsubscribe)
	mux.HandleFunc("POST /wholesale/resubscribe", deps.handleResubscribe)
	mux.HandleFunc("POST /resubscribe", deps.handleResubscribe)
	// Switch a local-delivery order to shop pickup from the confirmation email.
	// Public and token-authenticated for the same reason as the opt-out above —
	// it has to work straight from an inbox, with no session. GET only renders
	// a confirmation because inbox scanners fetch every link; POST acts. The
	// token authorizes one order and one action, and never signs anyone in.
	// See web/switch_to_pickup.go.
	mux.HandleFunc("GET /orders/switch-to-pickup", deps.handleSwitchToPickupPage)
	mux.HandleFunc("POST /orders/switch-to-pickup", deps.handleSwitchToPickup)
	mux.HandleFunc("GET /subscriptions/undo-skip", deps.handleUndoSkipPage)
	mux.HandleFunc("POST /subscriptions/undo-skip", deps.handleUndoSkip)
	// Put a working card on a past-due subscription straight from a dunning
	// email. Public and token-authenticated for the same reasons as the two
	// above; the Stripe session it opens is scoped to the card form alone.
	// See web/update_card.go.
	mux.HandleFunc("GET /subscriptions/update-card", deps.handleUpdateCardPage)
	mux.HandleFunc("POST /subscriptions/update-card", deps.handleUpdateCard)
	// A maintenance notice's links: the client's answer page and an outside
	// technician's job sheet. Public and token-authenticated like the three
	// above. See web/service_notice.go.
	mux.HandleFunc("GET /service/notice", deps.handleServiceNotice)
	mux.HandleFunc("POST /service/notice", deps.handleServiceNoticeRespond)
	mux.HandleFunc("POST /service/notice/seen", deps.handleServiceNoticeSeen)
	mux.HandleFunc("GET /service/job", deps.handleServiceJob)
	mux.HandleFunc("GET /privacy", deps.handlePrivacyPage)
	mux.HandleFunc("GET /terms", deps.handleTermsPage)
	mux.HandleFunc("GET /shipping", deps.handleShippingPage)
	mux.HandleFunc("GET /newsletter/thanks", deps.handleNewsletterThanksPage)
	// Newsletter signup proxies to listmonk so the honeypot and limiter run first.
	// Rate-limited per IP because the endpoint is unauthenticated and writes to
	// a third-party mailing list — the footer form was being scripted.
	newsletterIPLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.NewsletterIPLimit, ratelimit.NewsletterWindow, func(r *http.Request) string {
		return ratelimit.NewsletterIPKey(ratelimit.ClientIP(r))
	})
	mux.Handle("POST /newsletter/subscribe", newsletterIPLimit(http.HandlerFunc(deps.handleNewsletterSubscribe)))
	mux.HandleFunc("GET /help", deps.handleHelpIndex)
	mux.HandleFunc("GET /help/{slug}", deps.handleHelpArticle)

	// Cart routes
	mux.HandleFunc("POST /cart/add", deps.handleCartAdd)
	mux.HandleFunc("GET /cart", deps.handleCartView)
	mux.HandleFunc("POST /cart/update", deps.handleCartUpdateQuantity)
	mux.HandleFunc("POST /cart/remove", deps.handleCartRemoveItem)

	// Subscriptions landing page + the coffee personality quiz that feeds it
	mux.HandleFunc("GET /subscriptions", deps.handleSubscriptionsPage)
	mux.HandleFunc("GET /quiz", deps.handleQuizPage)

	// Subscribe routes. payment-intent is rate-limited per IP: it creates
	// Stripe customers + PaymentIntents without auth, a card-testing target.
	// confirm is left under the global limiter — it only finalizes an already-
	// succeeded PI (whose ID is an unguessable server secret) and creates no
	// Stripe resources, so it's not an abuse vector and must not lock out a
	// legitimate finalize after many address edits.
	subscribeIPLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.SubscribeIPLimit, ratelimit.SubscribeWindow, func(r *http.Request) string {
		return ratelimit.SubscribeIPKey(ratelimit.ClientIP(r))
	})
	mux.HandleFunc("GET /subscribe", deps.handleSubscribePage)
	mux.HandleFunc("GET /subscribe/box", deps.handleSubscribeBoxSummary)
	mux.HandleFunc("GET /api/subscribe/context", deps.handleSubscribeContext)
	mux.HandleFunc("GET /api/subscribe/catalog", deps.handleSubscribeCatalog)
	mux.Handle("POST /api/subscribe/payment-intent", subscribeIPLimit(http.HandlerFunc(deps.handleSubscribePaymentIntent)))
	mux.HandleFunc("POST /api/subscribe/confirm", deps.handleSubscribeConfirm)

	// Checkout routes
	mux.HandleFunc("GET /order/confirmed", deps.handleOrderConfirmed)
	// The confirmation page's "Where did you hear about us?" chips. Answered
	// only by the browser that paid (the rr_confirm_view cookie).
	mux.HandleFunc("POST /order/heard-about", deps.handleOrderHeardAbout)
	mux.HandleFunc("GET /checkout", deps.handleCheckoutPage)
	mux.HandleFunc("GET /api/checkout/cart", deps.handleCheckoutCart)
	mux.HandleFunc("POST /api/checkout/address", deps.handleCheckoutAddress)
	couponIPLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.CouponIPLimit, ratelimit.CouponWindow, func(r *http.Request) string {
		return ratelimit.CouponIPKey(ratelimit.ClientIP(r))
	})
	mux.Handle("POST /api/checkout/coupon", couponIPLimit(http.HandlerFunc(deps.handleCheckoutApplyCoupon)))
	mux.HandleFunc("DELETE /api/checkout/coupon", deps.handleCheckoutRemoveCoupon)
	// payment-intent is a card-testing target like the subscribe one: it
	// creates a Stripe PaymentIntent and an order with no sign-in. confirm
	// creates nothing at Stripe and stays under the global limiter.
	checkoutIPLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.CheckoutIPLimit, ratelimit.CheckoutWindow, func(r *http.Request) string {
		return ratelimit.CheckoutIPKey(ratelimit.ClientIP(r))
	})
	mux.Handle("POST /api/checkout/payment-intent", checkoutIPLimit(http.HandlerFunc(deps.handleCheckoutPaymentIntent)))
	mux.HandleFunc("POST /api/checkout/confirm", deps.handleCheckoutConfirm)

	// Wholesale application and password setup (public)
	mux.HandleFunc("GET /wholesale/apply", deps.handleWholesaleApplyPage)
	wholesaleApplyIPLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.WholesaleApplyIPLimit, ratelimit.WholesaleApplyWindow, func(r *http.Request) string {
		return ratelimit.WholesaleApplyIPKey(ratelimit.ClientIP(r))
	})
	mux.Handle("POST /wholesale/apply", wholesaleApplyIPLimit(http.HandlerFunc(deps.handleWholesaleApply)))
	mux.HandleFunc("GET /wholesale/setup", deps.handleWholesaleSetupPage)
	mux.HandleFunc("POST /wholesale/setup", deps.handleWholesaleSetup)
	// Teammate invite acceptance — public, authenticated by the emailed token.
	mux.HandleFunc("GET /wholesale/invite", deps.handleWholesaleInvitePage)
	mux.HandleFunc("POST /wholesale/invite", deps.handleWholesaleInviteAccept)

	// Wholesale white-label onboarding (public, invite-token gated)
	mux.HandleFunc("GET /wholesale/white-label", deps.handleWhiteLabelPage)
	whiteLabelIPLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.WhiteLabelIPLimit, ratelimit.WhiteLabelWindow, func(r *http.Request) string {
		return ratelimit.WhiteLabelIPKey(ratelimit.ClientIP(r))
	})
	mux.Handle("POST /wholesale/white-label", whiteLabelIPLimit(http.HandlerFunc(deps.handleWhiteLabelSubmit)))

	// Generic password setup/reset (admin-triggered, retail or wholesale customer)
	mux.HandleFunc("GET /account/password-setup", deps.handleAccountPasswordSetupPage)
	mux.HandleFunc("POST /account/password-setup", deps.handleAccountPasswordSetup)

	// Public staff invite password-setup (reached from the invite email link).
	mux.HandleFunc("GET /staff/setup", deps.handleStaffSetupPage)
	mux.HandleFunc("POST /staff/setup", deps.handleStaffSetup)

	// Retail account auth routes (magic link, no session required)
	magicLinkLimit := ratelimit.AuthLimit(deps.RateLimiter, ratelimit.AuthScopeRetail, ratelimit.AuthScopeRetail, ratelimit.MagicLinkIPLimit, ratelimit.MagicLinkIPLimit, ratelimit.MagicLinkWindow, func(r *http.Request) string {
		// Normalized so varying capitalization cannot mint a fresh bucket and
		// multiply the per-identifier allowance.
		return domain.NormalizeEmail(r.FormValue("email"))
	})
	mux.HandleFunc("GET /account/login", deps.handleAccountLoginPage)
	// The same form posts a magic-link request (email only) or a password
	// login. A password attempt counts against the account's password budget,
	// shared with the wholesale form; a magic-link request counts against the
	// email-sending budget, shared with forgot-password.
	retailPasswordLimit := ratelimit.AuthLimit(deps.RateLimiter, ratelimit.AuthScopeRetail, ratelimit.AuthScopeLoginGuess, ratelimit.MagicLinkIPLimit, ratelimit.AuthIdentifierLimit, ratelimit.MagicLinkWindow, func(r *http.Request) string {
		return domain.NormalizeEmail(r.FormValue("email"))
	})
	accountLogin := http.HandlerFunc(deps.handleAccountLoginRequest)
	accountLoginMagic, accountLoginPassword := magicLinkLimit(accountLogin), retailPasswordLimit(accountLogin)
	mux.Handle("POST /account/login", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("password") != "" {
			accountLoginPassword.ServeHTTP(w, r)
			return
		}
		accountLoginMagic.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /account/magic", deps.handleAccountMagicRedeem)
	mux.Handle("POST /account/logout", deps.requireCustomerSession(http.HandlerFunc(deps.handleAccountLogout)))

	// Public self-service password reset (retail or wholesale customer). Same
	// rate limit as magic-link login — the threat model (email enumeration /
	// spamming) is identical.
	mux.HandleFunc("GET /account/forgot-password", deps.handleAccountForgotPasswordPage)
	mux.Handle("POST /account/forgot-password", magicLinkLimit(http.HandlerFunc(deps.handleAccountForgotPassword)))

	// Security POST routes: rate-limited + authenticated. Registered at the outer
	// mux so the rate-limit middleware wraps the auth check (same pattern as wholesale
	// auth routes). The limiter uses the same IP-based limits as magic-link since the
	// threat model is identical: someone with a stolen session brute-forcing passwords.
	securityLimit := ratelimit.AuthLimit(deps.RateLimiter, ratelimit.AuthScopeSecurity, ratelimit.AuthScopeSecurity, ratelimit.MagicLinkIPLimit, ratelimit.MagicLinkIPLimit, ratelimit.MagicLinkWindow, func(r *http.Request) string {
		return ratelimit.ClientIP(r)
	})
	mux.Handle("POST /account/security/set", securityLimit(deps.requireRetailCustomer(http.HandlerFunc(deps.handleAccountPasswordSet))))
	mux.Handle("POST /account/security/change", securityLimit(deps.requireRetailCustomer(http.HandlerFunc(deps.handleAccountPasswordChange))))
	mux.Handle("POST /account/verify-email/send", magicLinkLimit(deps.requireRetailCustomer(http.HandlerFunc(deps.handleAccountVerifyEmailSend))))

	// Retail customer account routes — requires authenticated retail customer
	accountMux := http.NewServeMux()
	accountMux.HandleFunc("GET /account/{$}", deps.handleAccountHome)
	accountMux.HandleFunc("GET /account/settings", deps.handleAccountSettings)
	accountMux.HandleFunc("POST /account/settings", deps.handleAccountSettingsUpdate)
	accountMux.HandleFunc("GET /account/orders", deps.handleAccountOrders)
	accountMux.HandleFunc("GET /account/orders/{id}", deps.handleAccountOrderShow)
	accountMux.HandleFunc("GET /account/subscriptions", deps.handleAccountSubscriptions)
	accountMux.HandleFunc("POST /account/subscriptions/box/skip", deps.handleAccountSubscriptionBoxSkip)
	accountMux.HandleFunc("POST /account/subscriptions/box/pause", deps.handleAccountSubscriptionBoxPause)
	accountMux.HandleFunc("POST /account/subscriptions/box/add", deps.handleAccountSubscriptionBoxAdd)
	accountMux.HandleFunc("POST /account/subscriptions/{id}/edit", deps.handleAccountSubscriptionEdit)
	accountMux.HandleFunc("POST /account/subscriptions/{id}/pause", deps.handleAccountSubscriptionPause)
	accountMux.HandleFunc("POST /account/subscriptions/{id}/resume", deps.handleAccountSubscriptionResume)
	accountMux.HandleFunc("POST /account/subscriptions/{id}/skip", deps.handleAccountSubscriptionSkip)
	accountMux.HandleFunc("POST /account/subscriptions/{id}/undo-skip", deps.handleAccountSubscriptionUndoSkip)
	accountMux.HandleFunc("POST /account/subscriptions/{id}/cancel", deps.handleAccountSubscriptionCancel)
	accountMux.HandleFunc("POST /account/subscriptions/{id}/retry", deps.handleAccountSubscriptionRetry)
	accountMux.HandleFunc("POST /account/billing-portal", deps.handleAccountBillingPortal)
	accountMux.HandleFunc("GET /account/addresses", deps.handleAccountAddresses)
	accountMux.HandleFunc("POST /account/addresses", deps.handleAccountAddressCreate)
	accountMux.HandleFunc("POST /account/addresses/{id}", deps.handleAccountAddressUpdate)
	accountMux.HandleFunc("POST /account/addresses/{id}/delete", deps.handleAccountAddressDelete)
	accountMux.HandleFunc("POST /account/addresses/{id}/default", deps.handleAccountAddressSetDefault)
	accountMux.HandleFunc("GET /account/security", deps.handleAccountSecurity)
	mux.Handle("GET /account/{path...}", deps.requireRetailCustomer(metrics.RecordRoute(accountMux)))
	mux.Handle("POST /account/{path...}", deps.requireRetailCustomer(metrics.RecordRoute(accountMux)))

	// Wholesale auth routes (password, no session required)
	wholesaleAuthLimit := ratelimit.AuthLimit(deps.RateLimiter, ratelimit.AuthScopeWholesale, ratelimit.AuthScopeLoginGuess, ratelimit.AuthIPLimit, ratelimit.AuthIdentifierLimit, ratelimit.AuthWindow, func(r *http.Request) string {
		// Normalized so varying capitalization cannot mint a fresh bucket and
		// multiply the per-identifier allowance.
		return domain.NormalizeEmail(r.FormValue("email"))
	})
	mux.HandleFunc("GET /wholesale/login", deps.handleWholesaleLoginPage)
	mux.Handle("POST /wholesale/login", wholesaleAuthLimit(http.HandlerFunc(deps.handleWholesaleLogin)))

	// Wholesale logout (requires session)
	mux.Handle("POST /wholesale/logout", deps.requireCustomerSession(http.HandlerFunc(deps.handleWholesaleLogout)))

	// Wholesale portal — requires approved wholesale customer
	wholesaleMux := http.NewServeMux()
	wholesaleMux.HandleFunc("GET /wholesale/portal", deps.handleWholesaleQuickOrder)
	wholesaleMux.HandleFunc("POST /wholesale/portal/bulk-add", deps.handleWholesaleBulkAdd)
	wholesaleMux.HandleFunc("GET /wholesale/checkout", deps.handleWholesaleCheckoutPage)
	wholesaleMux.HandleFunc("GET /wholesale/order-confirmed", deps.handleWholesaleOrderConfirmed)
	wholesaleMux.HandleFunc("POST /wholesale/checkout/confirm", deps.handleWholesaleCheckoutConfirm)
	wholesaleMux.HandleFunc("POST /wholesale/cart/update", deps.handleWholesaleCartUpdate)
	wholesaleMux.HandleFunc("POST /wholesale/cart/remove", deps.handleWholesaleCartRemove)
	wholesaleMux.HandleFunc("GET /wholesale/help", deps.handleWholesaleHelpIndex)
	wholesaleMux.HandleFunc("GET /wholesale/help/{slug}", deps.handleWholesaleHelpArticle)
	// Wholesale account area (history, settings, addresses, security)
	wholesaleMux.HandleFunc("GET /wholesale/account", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/wholesale/account/orders", http.StatusSeeOther)
	})
	wholesaleMux.HandleFunc("GET /wholesale/account/orders", deps.handleWholesaleAccountOrders)
	wholesaleMux.HandleFunc("GET /wholesale/account/orders/{id}", deps.handleWholesaleAccountOrderShow)
	wholesaleMux.HandleFunc("POST /wholesale/account/orders/{id}/reorder", deps.handleWholesaleReorder)
	// GET entry point for the reminder email's "Reorder This" button — resolves
	// the customer's last order server-side (see handleWholesaleReorderLatest).
	wholesaleMux.HandleFunc("GET /wholesale/reorder", deps.handleWholesaleReorderLatest)
	wholesaleMux.HandleFunc("GET /wholesale/account/settings", deps.handleWholesaleAccountSettings)
	wholesaleMux.HandleFunc("POST /wholesale/account/settings", deps.handleWholesaleAccountSettingsUpdate)
	wholesaleMux.HandleFunc("GET /wholesale/account/addresses", deps.handleWholesaleAccountAddresses)
	wholesaleMux.HandleFunc("POST /wholesale/account/addresses", deps.handleWholesaleAccountAddressCreate)
	wholesaleMux.HandleFunc("POST /wholesale/account/addresses/{id}", deps.handleWholesaleAccountAddressUpdate)
	wholesaleMux.HandleFunc("POST /wholesale/account/addresses/{id}/delete", deps.handleWholesaleAccountAddressDelete)
	wholesaleMux.HandleFunc("POST /wholesale/account/addresses/{id}/default", deps.handleWholesaleAccountAddressSetDefault)
	wholesaleMux.HandleFunc("GET /wholesale/account/team", deps.handleWholesaleTeam)
	wholesaleMux.HandleFunc("POST /wholesale/account/team/invite", deps.handleWholesaleTeamInvite)
	wholesaleMux.HandleFunc("POST /wholesale/account/team/{id}/resend", deps.handleWholesaleTeamResend)
	wholesaleMux.HandleFunc("POST /wholesale/account/team/{id}/revoke", deps.handleWholesaleTeamRevoke)
	wholesaleMux.HandleFunc("POST /wholesale/account/team/{id}/notifications", deps.handleWholesaleTeamNotifications)
	wholesaleMux.HandleFunc("GET /wholesale/account/security", deps.handleWholesaleAccountSecurity)
	wholesaleMux.HandleFunc("POST /wholesale/account/security/set", deps.handleWholesaleAccountPasswordSet)
	wholesaleMux.HandleFunc("POST /wholesale/account/security/change", deps.handleWholesaleAccountPasswordChange)

	// Equipment service module, customer side. Rate-limited per account rather
	// than per IP — a cafe is one account behind one router, so an IP bucket
	// would let the manager's report lock out the barista's.
	//
	// Registered on the inner mux so the limiter runs after the auth check and
	// can read the customer from the session, the same arrangement the account
	// security routes use.
	serviceReportLimit := ratelimit.EndpointLimit(deps.RateLimiter, ratelimit.ServiceReportLimit, ratelimit.ServiceReportWindow, func(r *http.Request) string {
		customer, ok := auth.CustomerFromContext(r.Context())
		if !ok {
			return ""
		}
		return ratelimit.ServiceReportKey(customer.ID.String())
	})
	wholesaleMux.HandleFunc("GET /wholesale/account/equipment", deps.handleWholesaleEquipment)
	wholesaleMux.Handle("POST /wholesale/account/equipment/{id}/report",
		serviceReportLimit(http.HandlerFunc(deps.handleWholesaleEquipmentReport)))

	// withModules puts the instance's enabled set on the context so the portal
	// nav can decide whether the Equipment row exists at all. It costs one read
	// of the app-layer cache, and without it the row is hidden everywhere.
	portal := deps.withModules(deps.requireApprovedWholesale(metrics.RecordRoute(wholesaleMux)))
	mux.Handle("GET /wholesale/reorder", portal)
	mux.Handle("GET /wholesale/portal", portal)
	mux.Handle("GET /wholesale/portal/", portal)
	mux.Handle("POST /wholesale/portal/{path...}", portal)
	mux.Handle("GET /wholesale/checkout", portal)
	mux.Handle("GET /wholesale/checkout/", portal)
	mux.Handle("GET /wholesale/order-confirmed", portal)
	mux.Handle("POST /wholesale/checkout/{path...}", portal)
	mux.Handle("POST /wholesale/cart/{path...}", portal)
	mux.Handle("GET /wholesale/help", portal)
	mux.Handle("GET /wholesale/help/{slug}", portal)
	mux.Handle("GET /wholesale/account", portal)
	mux.Handle("GET /wholesale/account/{path...}", portal)
	mux.Handle("POST /wholesale/account/{path...}", portal)

	// The equipment routes get their own mounts so requireModule can wrap them
	// without touching the rest of the account area — the {path...} catch-all
	// above is one handler for every account page, and gating that would take
	// the whole portal down with the module. Both patterns beat the catch-all
	// on specificity, so ServeMux routes here first.
	//
	// requireModule sits outside requireApprovedWholesale, matching the admin
	// side: on a shop that does not run the module these URLs must look like
	// URLs that were never built, to a signed-out visitor as much as to a
	// signed-in one.
	servicePortal := deps.withModules(deps.requireModule(domain.ModuleEquipmentService,
		deps.requireApprovedWholesale(metrics.RecordRoute(wholesaleMux))))
	mux.Handle("GET /wholesale/account/equipment", servicePortal)
	mux.Handle("POST /wholesale/account/equipment/{id}/report", servicePortal)

	// Staff auth routes (no session required)
	staffAuthLimit := ratelimit.AuthLimit(deps.RateLimiter, ratelimit.AuthScopeStaff, ratelimit.AuthScopeStaff, ratelimit.StaffIPLimit, ratelimit.StaffIdentifierLimit, ratelimit.StaffWindow, func(r *http.Request) string {
		// Normalized so varying capitalization cannot mint a fresh bucket and
		// multiply the per-identifier allowance.
		return domain.NormalizeEmail(r.FormValue("email"))
	})
	mux.HandleFunc("GET /auth/staff/login", deps.handleStaffLoginPage)
	mux.Handle("POST /auth/staff/login", staffAuthLimit(http.HandlerFunc(deps.handleStaffLogin)))

	// Admin routes — all require staff session
	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET /admin/", deps.handleAdminDashboard)
	adminMux.HandleFunc("GET /admin/dashboard/top-sellers", deps.handleAdminTopSellers)
	adminMux.HandleFunc("GET /admin/dashboard/renewals", deps.handleAdminRenewalForecast)
	adminMux.HandleFunc("GET /admin/dashboard/revenue", deps.handleAdminRevenue)
	adminMux.HandleFunc("GET /admin/dashboard/subscriptions", deps.handleAdminSubscriptionsTrend)
	adminMux.HandleFunc("GET /admin/dashboard/active-customers", deps.handleAdminActiveCustomers)

	// Admin catalog — categories
	adminMux.HandleFunc("GET /admin/categories", deps.handleAdminCategoryList)
	adminMux.HandleFunc("POST /admin/categories", deps.handleAdminCategoryCreate)
	adminMux.HandleFunc("POST /admin/categories/{id}", deps.handleAdminCategoryUpdate)
	adminMux.HandleFunc("POST /admin/categories/{id}/delete", deps.handleAdminCategoryDelete)

	// Admin catalog — products
	adminMux.HandleFunc("GET /admin/nav-badges", deps.handleAdminNavBadges)
	adminMux.HandleFunc("GET /admin/catalog", deps.handleAdminProductList)
	adminMux.HandleFunc("GET /admin/catalog/new", deps.handleAdminProductNew)
	adminMux.HandleFunc("POST /admin/catalog", deps.handleAdminProductCreate)
	adminMux.HandleFunc("GET /admin/catalog/{id}", deps.handleAdminProductEdit)
	adminMux.HandleFunc("POST /admin/catalog/{id}", deps.handleAdminProductUpdate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/status", deps.handleAdminProductStatusUpdate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/subscribable", deps.handleAdminProductSubscribableUpdate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/featured", deps.handleAdminProductFeaturedUpdate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/visibility", deps.handleAdminProductVisibilityUpdate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/white-label-base", deps.handleAdminProductWhiteLabelBase)
	adminMux.HandleFunc("POST /admin/catalog/{id}/follow-on", deps.handleAdminProductFollowOn)
	adminMux.HandleFunc("POST /admin/catalog/{id}/clone", deps.handleAdminProductClone)
	adminMux.HandleFunc("POST /admin/catalog/{id}/delete", deps.handleAdminProductDelete)
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants", deps.handleAdminVariantCreate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants/{variantID}", deps.handleAdminVariantUpdate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants/{variantID}/channels", deps.handleAdminVariantChannels)
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants/{variantID}/wholesale-moq", deps.handleAdminVariantWholesaleMOQ)
	adminMux.Handle("POST /admin/catalog/{id}/variants/{variantID}/picks", deps.requirePermission(auth.PermManageProducts, http.HandlerFunc(deps.handleAdminVariantPickRule)))
	adminMux.Handle("POST /admin/catalog/{id}/variants/{variantID}/roasted-as", deps.requirePermission(auth.PermManageProducts, http.HandlerFunc(deps.handleAdminVariantRoastedAs)))
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants/{variantID}/archive", deps.handleAdminVariantArchive)
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants/{variantID}/unarchive", deps.handleAdminVariantUnarchive)
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants/{variantID}/delete", deps.handleAdminVariantDelete)
	adminMux.HandleFunc("POST /admin/catalog/{id}/variants/{variantID}/price", deps.handleAdminVariantPriceUpdate)
	// Whole-grid save from the product Pricing tab: base prices and every price
	// list override in one transaction.
	adminMux.HandleFunc("POST /admin/catalog/{id}/pricing", deps.handleAdminProductPricingUpdate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/options", deps.handleAdminOptionCreate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/options/{optionID}/delete", deps.handleAdminOptionDelete)
	adminMux.HandleFunc("POST /admin/catalog/{id}/options/{optionID}/values", deps.handleAdminOptionValueCreate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/options/{optionID}/values/{valueID}/delete", deps.handleAdminOptionValueDelete)

	// Admin catalog — media
	adminMux.HandleFunc("POST /admin/images/upload-url", deps.handleAdminImageUploadURL)
	adminMux.HandleFunc("POST /admin/catalog/{id}/images", deps.handleAdminProductImageCreate)
	adminMux.HandleFunc("POST /admin/catalog/{id}/images/{imageID}/delete", deps.handleAdminProductImageDelete)
	adminMux.HandleFunc("POST /admin/catalog/{id}/images/{imageID}/primary", deps.handleAdminProductImageSetPrimary)
	adminMux.HandleFunc("POST /admin/catalog/{id}/images/reorder", deps.handleAdminProductImageReorder)

	// Orders, fulfillment and carrier labels. See registerOrderRoutes for the
	// permission each one needs.
	deps.registerOrderRoutes(adminMux)

	// Admin customers
	adminMux.HandleFunc("GET /admin/customers", deps.handleAdminCustomerList)
	// The wholesale channel of the same list — same handler, different scope.
	adminMux.HandleFunc("GET /admin/customers/wholesale", deps.handleAdminCustomerList)
	adminMux.HandleFunc("GET /admin/customers/{id}", deps.handleAdminCustomerShow)
	// Changing a customer's sign-in address is the front half of an account
	// takeover, so unlike its neighbours it is gated on customers:write rather
	// than plain staff-session access.
	adminMux.Handle("POST /admin/customers/{id}/email", deps.requirePermission(auth.PermEditCustomers, http.HandlerFunc(deps.handleAdminCustomerEmail)))
	adminMux.HandleFunc("POST /admin/customers/{id}/payment-terms", deps.handleAdminCustomerPaymentTerms)
	adminMux.HandleFunc("POST /admin/customers/{id}/price-list", deps.handleAdminCustomerPriceList)
	adminMux.HandleFunc("POST /admin/customers/{id}/billing-method", deps.handleAdminCustomerBillingMethod)
	adminMux.HandleFunc("POST /admin/customers/{id}/local-fulfillment", deps.handleAdminCustomerLocalFulfillment)
	adminMux.HandleFunc("POST /admin/customers/{id}/send-password-setup", deps.handleAdminCustomerSendPasswordSetup)
	adminMux.HandleFunc("POST /admin/customers/{id}/send-verification", deps.handleAdminCustomerSendVerification)
	adminMux.HandleFunc("POST /admin/customers/{id}/send-white-label-invite", deps.handleAdminCustomerSendWhiteLabelInvite)
	adminMux.Handle("POST /admin/customers/{id}/order-reminders", deps.requirePermission(auth.PermEditCustomers, http.HandlerFunc(deps.handleAdminCustomerOrderReminders)))

	// Admin price lists
	adminMux.HandleFunc("GET /admin/price-lists", deps.handleAdminPriceListList)
	adminMux.HandleFunc("GET /admin/price-lists/{id}", deps.handleAdminPriceListShow)
	adminMux.HandleFunc("POST /admin/price-lists", deps.handleAdminPriceListCreate)
	adminMux.HandleFunc("POST /admin/price-lists/{id}", deps.handleAdminPriceListUpdate)
	adminMux.HandleFunc("POST /admin/price-lists/{id}/delete", deps.handleAdminPriceListDelete)
	adminMux.HandleFunc("GET /admin/price-lists/prices", deps.handleAdminPriceListPrices)
	adminMux.HandleFunc("POST /admin/price-lists/prices/bulk", deps.handleAdminPriceListPriceBulkUpdate)
	adminMux.HandleFunc("GET /admin/price-lists/{listID}/products/{productID}/tiers", deps.handleAdminPriceListTiers)
	adminMux.HandleFunc("POST /admin/price-lists/{listID}/products/{productID}/tiers", deps.handleAdminPriceListTiersUpdate)

	// Admin subscription plans
	adminMux.HandleFunc("GET /admin/plans", deps.handleAdminPlanList)
	adminMux.HandleFunc("POST /admin/plans", deps.handleAdminPlanCreate)
	adminMux.HandleFunc("POST /admin/plans/{id}/deactivate", deps.handleAdminPlanDeactivate)
	adminMux.HandleFunc("POST /admin/plans/{id}/activate", deps.handleAdminPlanActivate)
	adminMux.HandleFunc("POST /admin/plans/{id}/discount", deps.handleAdminPlanUpdateDiscount)

	// Admin subscriptions
	adminMux.HandleFunc("GET /admin/subscriptions", deps.handleAdminSubscriptionList)
	adminMux.HandleFunc("GET /admin/subscriptions/{id}", deps.handleAdminSubscriptionShow)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/pause", deps.handleAdminSubscriptionPause)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/resume", deps.handleAdminSubscriptionResume)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/skip", deps.handleAdminSubscriptionSkip)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/undo-skip", deps.handleAdminSubscriptionUndoSkip)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/retry", deps.handleAdminSubscriptionRetry)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/grandfather-shipping", deps.handleAdminSubscriptionGrandfatherShipping)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/cancel", deps.handleAdminSubscriptionCancel)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/variant", deps.handleAdminSubscriptionVariantUpdate)
	adminMux.HandleFunc("POST /admin/subscriptions/{id}/plan", deps.handleAdminSubscriptionPlanUpdate)

	// Delivery driver page. Public and token-authenticated: the driver scans a
	// QR at packout and works from their own phone, with no account. The token
	// grants exactly one route and stops working when that route completes.
	// Both stop actions are POST-only so a link prefetcher cannot resolve a
	// delivery on the driver's behalf.
	mux.HandleFunc("GET /routes/{token}", deps.handleDriverRoute)
	mux.HandleFunc("POST /routes/{token}/stops/{stopID}/delivered", deps.handleDriverStopDelivered)
	mux.HandleFunc("POST /routes/{token}/stops/{stopID}/skip", deps.handleDriverStopSkipped)

	// Admin fulfillment & shipping: the queue, load list and labels are in
	// registerOrderRoutes.

	// Delivery route planning. Gated on orders:fulfill, the permission that
	// moves orders out the door: planning a route commits orders to a van.
	// Reading the queue and load list it is planned from needs only
	// orders:view (registerOrderRoutes).
	adminMux.Handle("POST /admin/fulfillment/route/plan", deps.requirePermission(auth.PermUpdateFulfillment, http.HandlerFunc(deps.handleAdminRoutePlan)))
	adminMux.Handle("GET /admin/routes", deps.requirePermission(auth.PermUpdateFulfillment, http.HandlerFunc(deps.handleAdminRouteList)))
	adminMux.Handle("GET /admin/routes/{id}", deps.requirePermission(auth.PermUpdateFulfillment, http.HandlerFunc(deps.handleAdminRouteShow)))
	adminMux.Handle("GET /admin/routes/{id}/qr.png", deps.requirePermission(auth.PermUpdateFulfillment, http.HandlerFunc(deps.handleAdminRouteQR)))
	adminMux.Handle("POST /admin/routes/{id}/activate", deps.requirePermission(auth.PermUpdateFulfillment, http.HandlerFunc(deps.handleAdminRouteActivate)))
	adminMux.Handle("POST /admin/routes/{id}/complete", deps.requirePermission(auth.PermUpdateFulfillment, http.HandlerFunc(deps.handleAdminRouteComplete)))
	adminMux.Handle("POST /admin/routes/{id}/stops/{stopID}/remove", deps.requirePermission(auth.PermUpdateFulfillment, http.HandlerFunc(deps.handleAdminRouteStopRemove)))

	// Admin discounts
	adminMux.HandleFunc("GET /admin/discounts", deps.handleAdminDiscountList)
	adminMux.HandleFunc("POST /admin/discounts", deps.handleAdminDiscountCreate)
	adminMux.HandleFunc("GET /admin/discounts/{id}", deps.handleAdminDiscountShow)
	adminMux.HandleFunc("POST /admin/discounts/{id}", deps.handleAdminDiscountUpdate)
	adminMux.HandleFunc("POST /admin/discounts/{id}/deactivate", deps.handleAdminDiscountDeactivate)
	adminMux.HandleFunc("POST /admin/discounts/{id}/activate", deps.handleAdminDiscountActivate)
	adminMux.HandleFunc("POST /admin/discounts/{id}/referral", deps.handleAdminDiscountReferralSet)
	adminMux.HandleFunc("POST /admin/discounts/{id}/referral/clear", deps.handleAdminDiscountReferralClear)
	adminMux.HandleFunc("POST /admin/discounts/{id}/banner", deps.handleAdminDiscountBanner)
	adminMux.HandleFunc("GET /admin/referrals", deps.handleAdminReferralList)
	adminMux.HandleFunc("POST /admin/referrals/{id}/sent", deps.handleAdminReferralSent)

	// Admin team / staff management — admin-only (staff:write). Wrapped in
	// requirePermission; requireStaffSession (mounting the whole adminMux) has
	// already put the authenticated staff on the context.
	adminMux.Handle("GET /admin/staff", deps.requirePermission(auth.PermManageStaff, http.HandlerFunc(deps.handleAdminStaffList)))
	adminMux.Handle("POST /admin/staff", deps.requirePermission(auth.PermManageStaff, http.HandlerFunc(deps.handleAdminStaffInvite)))
	adminMux.Handle("POST /admin/staff/{id}/role", deps.requirePermission(auth.PermManageStaff, http.HandlerFunc(deps.handleAdminStaffRole)))
	adminMux.Handle("POST /admin/staff/{id}/activate", deps.requirePermission(auth.PermManageStaff, http.HandlerFunc(deps.handleAdminStaffActivate)))
	adminMux.Handle("POST /admin/staff/{id}/deactivate", deps.requirePermission(auth.PermManageStaff, http.HandlerFunc(deps.handleAdminStaffDeactivate)))
	adminMux.Handle("POST /admin/staff/{id}/resend-invite", deps.requirePermission(auth.PermManageStaff, http.HandlerFunc(deps.handleAdminStaffResendInvite)))

	// Admin wholesale
	adminMux.HandleFunc("GET /admin/wholesale", deps.handleAdminWholesaleRedirect)
	adminMux.HandleFunc("GET /admin/wholesale/reminders", deps.handleAdminWholesaleReminders)
	// Sending mail to the whole active wholesale list is a customer-write action,
	// not a view — gate it behind the same permission as editing an account.

	// Announcements — staff-composed notices to a whole customer audience.
	// Viewing is gated on customers:view like the rest of the section; every
	// path that puts mail in flight needs customers:write.
	adminMux.Handle("GET /admin/announcements", deps.requirePermission(auth.PermViewCustomers, http.HandlerFunc(deps.handleAdminAnnouncements)))
	adminMux.Handle("GET /admin/announcements/new", deps.requirePermission(auth.PermEditCustomers, http.HandlerFunc(deps.handleAdminAnnouncementNew)))
	adminMux.Handle("GET /admin/announcements/{id}", deps.requirePermission(auth.PermViewCustomers, http.HandlerFunc(deps.handleAdminAnnouncementShow)))
	adminMux.Handle("POST /admin/announcements", deps.requirePermission(auth.PermEditCustomers, http.HandlerFunc(deps.handleAdminAnnouncementCreate)))
	adminMux.Handle("POST /admin/announcements/test", deps.requirePermission(auth.PermEditCustomers, http.HandlerFunc(deps.handleAdminAnnouncementTest)))
	adminMux.Handle("POST /admin/announcements/{id}/cancel", deps.requirePermission(auth.PermEditCustomers, http.HandlerFunc(deps.handleAdminAnnouncementCancel)))
	adminMux.Handle("POST /admin/customers/{id}/announcements", deps.requirePermission(auth.PermEditCustomers, http.HandlerFunc(deps.handleAdminCustomerAnnouncements)))
	adminMux.HandleFunc("POST /admin/wholesale/{id}/price-list", deps.handleAdminWholesalePriceList)
	adminMux.HandleFunc("POST /admin/wholesale/{id}/approve", deps.handleAdminWholesaleApprove)
	adminMux.HandleFunc("POST /admin/wholesale/{id}/decline", deps.handleAdminWholesaleDecline)
	adminMux.HandleFunc("POST /admin/wholesale/{id}/suspend", deps.handleAdminWholesaleSuspend)
	adminMux.HandleFunc("POST /admin/wholesale/{id}/reactivate", deps.handleAdminWholesaleReactivate)

	// Admin invoices
	adminMux.HandleFunc("GET /admin/invoices/{id}", deps.handleAdminInvoiceShow)
	adminMux.HandleFunc("POST /admin/invoices", deps.handleAdminInvoiceCreate)
	adminMux.HandleFunc("POST /admin/invoices/{id}/send", deps.handleAdminInvoiceSend)
	adminMux.HandleFunc("POST /admin/invoices/{id}/payment", deps.handleAdminInvoiceRecordPayment)
	adminMux.HandleFunc("POST /admin/invoices/{id}/void", deps.handleAdminInvoiceVoid)

	// Admin attributes
	adminMux.HandleFunc("GET /admin/attributes", deps.handleAdminAttributeSetList)
	adminMux.HandleFunc("POST /admin/attributes", deps.handleAdminAttributeSetCreate)
	adminMux.HandleFunc("GET /admin/attributes/{id}", deps.handleAdminAttributeSetEdit)
	adminMux.HandleFunc("POST /admin/attributes/{id}", deps.handleAdminAttributeSetUpdate)
	adminMux.HandleFunc("POST /admin/attributes/{id}/delete", deps.handleAdminAttributeSetDelete)
	adminMux.HandleFunc("POST /admin/attributes/{id}/keys", deps.handleAdminAttributeKeyCreate)
	adminMux.HandleFunc("GET /admin/attributes/{id}/keys/{keyID}", deps.handleAdminAttributeKeyEdit)
	adminMux.HandleFunc("POST /admin/attributes/{id}/keys/{keyID}", deps.handleAdminAttributeKeyUpdate)
	adminMux.HandleFunc("POST /admin/attributes/{id}/keys/{keyID}/delete", deps.handleAdminAttributeKeyDelete)

	// Product attributes (on product edit page)
	adminMux.HandleFunc("POST /admin/catalog/{id}/attributes/assign", deps.handleAdminProductAttributeAssign)
	adminMux.HandleFunc("POST /admin/catalog/{id}/attributes/remove", deps.handleAdminProductAttributeRemove)
	adminMux.HandleFunc("POST /admin/catalog/{id}/attributes/save", deps.handleAdminProductAttributeSave)

	// Admin settings / integrations. Admin-only, every route: these are
	// store-wide rules rather than any one department's work, and the blast
	// radius is the whole shop — the flat rate every customer is charged, the
	// origin address labels are bought against, the QuickBooks connection all
	// wholesale invoicing runs through. The settings entry in the user menu is
	// hidden for roles without the permission (layouts/admin.templ), so nobody
	// is offered a link that 403s.
	//
	// The QuickBooks OAuth callback is gated on the same permission as the rest.
	// It is the staffer's own browser coming back from Intuit, and only someone
	// who could reach the connect route could have started the flow. The return
	// is a cross-site top-level navigation, which the staff session cookie has
	// to survive or this route 303s to the login page before the handler runs —
	// that is why the session cookie is SameSite=Lax rather than Strict
	// (auth.go). The OAuth state cookie is Lax for the same reason.
	settingsRoute := func(pattern string, h http.HandlerFunc) {
		adminMux.Handle(pattern, deps.requirePermission(auth.PermManageSystem, h))
	}
	settingsRoute("GET /admin/settings", deps.handleAdminSettings)
	// API tokens: the admin's own, and the agent accounts'. The page that
	// answers a create holds the token, so it is a POST answer, not a redirect.
	settingsRoute("GET "+apiTokensPath, deps.handleAdminAPITokens)
	settingsRoute("POST "+apiTokensPath, deps.handleAdminAPITokenCreate)
	settingsRoute("POST "+apiTokensPath+"/{id}/revoke", deps.handleAdminAPITokenRevoke)
	// The shipping form posts to the tab's own URL rather than a verb path.
	// A rejected save re-renders in place instead of redirecting, and hx-boost
	// pushes the action into history — so that URL has to answer GET, or a
	// refresh after a rejected save lands on a 405.
	settingsRoute("POST /admin/settings", deps.handleAdminShippingSettingsUpdate)
	// Postponements get verb paths of their own rather than sharing the shipping
	// form's POST. They are separate small forms on the same page, and folding
	// them into the twenty-field save would mean a mistyped rate discards a
	// holiday somebody just marked. Both redirect, so neither needs a GET route.
	settingsRoute("POST /admin/settings/delivery-postponements", deps.handleAdminDeliveryPostponementCreate)
	settingsRoute("POST /admin/settings/delivery-postponements/delete", deps.handleAdminDeliveryPostponementDelete)
	settingsRoute("GET /admin/settings/wholesale", deps.handleAdminSettingsWholesale)
	settingsRoute("GET /admin/settings/integrations", deps.handleAdminSettingsIntegrations)
	settingsRoute("POST /admin/settings/default-price-list", deps.handleAdminDefaultPriceListUpdate)
	settingsRoute("GET /admin/settings/modules", deps.handleAdminSettingsModules)
	settingsRoute("POST /admin/settings/modules", deps.handleAdminModuleToggle)

	// Service settings — the crew's hourly cost. Module-gated as well as
	// permission-gated: on a shop that does not service machines the rate means
	// nothing, and the tab is not drawn either.
	settingsServiceRoute := func(pattern string, h http.HandlerFunc) {
		adminMux.Handle(pattern, deps.requireModule(domain.ModuleEquipmentService,
			deps.requirePermission(auth.PermManageSystem, h)))
	}
	settingsServiceRoute("GET /admin/settings/service", deps.handleAdminSettingsService)
	settingsServiceRoute("POST /admin/settings/service", deps.handleAdminServiceLaborRatesUpdate)
	settingsServiceRoute("POST /admin/settings/service/notices", deps.handleAdminServiceNoticesToggle)
	settingsRoute("GET /admin/settings/box-presets", deps.handleAdminBoxPresets)
	settingsRoute("POST /admin/settings/box-presets", deps.handleAdminBoxPresetCreate)
	settingsRoute("POST /admin/settings/box-presets/{id}", deps.handleAdminBoxPresetUpdate)
	settingsRoute("POST /admin/settings/box-presets/{id}/delete", deps.handleAdminBoxPresetDelete)
	settingsRoute("GET /admin/settings/integrations/quickbooks/connect", deps.handleAdminQBConnect)
	settingsRoute("GET /admin/settings/integrations/quickbooks/callback", deps.handleAdminQBCallback)
	settingsRoute("POST /admin/settings/integrations/quickbooks/disconnect", deps.handleAdminQBDisconnect)
	// Which Intuit app the shop connects through. A separate form from the
	// items one below and from the connect flow above: it is the only one that
	// carries credentials, and the only one refused while connected.
	// Posts to the tab's own URL, not a verb path, because a rejected save
	// re-renders in place — see renderIntegrations and the note on the
	// shipping form above, which makes the same trade for the same reason.
	settingsRoute("POST /admin/settings/integrations", deps.handleAdminQBAppConfigUpdate)
	settingsRoute("POST /admin/settings/integrations/quickbooks/app/clear", deps.handleAdminQBAppConfigClear)
	// Shadow billing: the review list, and the switch that decides whether
	// wholesale customers are actually invoiced. Same admin-only gate as the
	// rest of settings — going live is the highest-blast-radius button in the
	// product.
	settingsRoute("GET /admin/settings/integrations/quickbooks/preview", deps.handleAdminQBPreview)
	settingsRoute("POST /admin/settings/integrations/quickbooks/billing-mode", deps.handleAdminQBBillingModeUpdate)
	// Which QB items invoices bill against — the income-account mapping, which
	// belongs to the bookkeeper rather than to a redeploy.
	settingsRoute("POST /admin/settings/integrations/quickbooks/items", deps.handleAdminQBItemsUpdate)
	// Bill an order that test mode recorded instead of invoicing. Without this
	// the invoice chain is only ever started by wholesale checkout, and every
	// order placed during a proof period would be stranded.
	settingsRoute("POST /admin/settings/integrations/quickbooks/preview/{id}/bill", deps.handleAdminQBBillOrder)

	// --- Equipment service module ---
	//
	// requireModule wraps requirePermission, not the other way round: on a shop
	// that has not switched the module on these URLs must 404 for everyone,
	// including admins, rather than 403 for some roles and 404 for others.
	serviceRead := func(pattern string, h http.HandlerFunc) {
		adminMux.Handle(pattern, deps.requireModule(domain.ModuleEquipmentService,
			deps.requirePermission(auth.PermViewService, h)))
	}
	serviceWrite := func(pattern string, h http.HandlerFunc) {
		adminMux.Handle(pattern, deps.requireModule(domain.ModuleEquipmentService,
			deps.requirePermission(auth.PermWriteService, h)))
	}
	// The queue is the section's front door — it is what staff open Service to
	// look at.
	serviceRead("GET /admin/service", deps.handleAdminServiceTicketList)
	serviceWrite("GET /admin/service/tickets/new", deps.handleAdminServiceTicketNew)
	// The machine picker fragment, refreshed when the customer select changes.
	serviceWrite("GET /admin/service/tickets/machines", deps.handleAdminServiceTicketMachines)
	serviceWrite("POST /admin/service/tickets", deps.handleAdminServiceTicketCreate)
	serviceRead("GET /admin/service/tickets/{id}", deps.handleAdminServiceTicketShow)
	serviceWrite("POST /admin/service/tickets/{id}/status", deps.handleAdminServiceTicketStatus)
	serviceWrite("POST /admin/service/tickets/{id}/assign", deps.handleAdminServiceTicketAssign)
	serviceWrite("POST /admin/service/tickets/{id}/notes", deps.handleAdminServiceTicketNote)
	// Parts and hours are sub-records of a ticket: every one of these posts
	// from the ticket page and redirects straight back to it.
	serviceWrite("POST /admin/service/tickets/{id}/parts", deps.handleAdminServicePartAdd)
	serviceWrite("POST /admin/service/tickets/{id}/parts/{childID}/status", deps.handleAdminServicePartStatus)
	serviceWrite("POST /admin/service/tickets/{id}/parts/{childID}/delete", deps.handleAdminServicePartDelete)
	serviceWrite("POST /admin/service/tickets/{id}/time", deps.handleAdminServiceTimeLog)
	serviceWrite("POST /admin/service/tickets/{id}/time/{childID}/delete", deps.handleAdminServiceTimeDelete)
	serviceWrite("POST /admin/service/tickets/{id}/time/{childID}/rate", deps.handleAdminServiceTimeReprice)

	serviceRead("GET /admin/service/equipment", deps.handleAdminEquipmentList)
	// Registered before the {id} pattern would shadow it — "new" is not a uuid,
	// but Go's mux prefers the more specific literal either way, and stating it
	// here keeps the intent obvious.
	serviceWrite("GET /admin/service/equipment/new", deps.handleAdminEquipmentNew)
	// The site picker fragment, refreshed when the customer select changes.
	serviceWrite("GET /admin/service/equipment/addresses", deps.handleAdminEquipmentAddresses)
	serviceWrite("POST /admin/service/equipment", deps.handleAdminEquipmentCreate)
	serviceWrite("POST /admin/service/equipment/scan", deps.handleAdminEquipmentScan)
	serviceRead("GET /admin/service/equipment/{id}/photo", deps.handleAdminEquipmentPhoto)
	serviceRead("GET /admin/service/equipment/{id}", deps.handleAdminEquipmentShow)
	serviceWrite("GET /admin/service/equipment/{id}/edit", deps.handleAdminEquipmentEdit)
	serviceWrite("POST /admin/service/equipment/{id}", deps.handleAdminEquipmentUpdate)
	serviceWrite("POST /admin/service/equipment/{id}/status", deps.handleAdminEquipmentStatus)

	// Preventive maintenance. The plan pages are shop-wide templates; the
	// assignment routes hang off a machine, which is where staff actually put
	// one on.
	serviceRead("GET /admin/service/maintenance", deps.handleAdminMaintenanceList)
	serviceRead("GET /admin/service/maintenance/calendar", deps.handleAdminMaintenanceCalendar)
	serviceWrite("POST /admin/service/maintenance/run", deps.handleAdminMaintenanceRun)
	serviceWrite("POST /admin/service/notices/{id}/resend", deps.handleAdminServiceNoticeResend)
	serviceWrite("GET /admin/service/notices/{id}/open/{who}", deps.handleAdminServiceNoticeOpen)
	serviceRead("GET /admin/service/technicians", deps.handleAdminTechnicianList)
	serviceWrite("POST /admin/service/technicians", deps.handleAdminTechnicianCreate)
	serviceWrite("POST /admin/service/technicians/{id}", deps.handleAdminTechnicianUpdate)
	serviceRead("GET /admin/service/manufacturers", deps.handleAdminServiceManufacturers)
	serviceWrite("POST /admin/service/maintenance/{id}/complete", deps.handleAdminMaintenanceComplete)
	serviceWrite("POST /admin/service/maintenance/{id}/skip", deps.handleAdminMaintenanceSkip)

	serviceRead("GET /admin/service/plans", deps.handleAdminServicePlanList)
	serviceWrite("POST /admin/service/plans", deps.handleAdminServicePlanCreate)
	serviceRead("GET /admin/service/plans/{id}", deps.handleAdminServicePlanShow)
	serviceWrite("POST /admin/service/plans/{id}", deps.handleAdminServicePlanUpdate)
	serviceWrite("POST /admin/service/plans/{id}/retire", deps.handleAdminServicePlanRetire)
	serviceWrite("POST /admin/service/plans/{id}/reactivate", deps.handleAdminServicePlanReactivate)
	serviceWrite("POST /admin/service/plans/{id}/delete", deps.handleAdminServicePlanDelete)
	// Both task POSTs re-render in place on rejection rather than redirecting,
	// so their URLs are pushed into history by hx-boost and have to answer GET —
	// the same rule the shipping form follows. Neither is a page in its own
	// right, so GET sends you back to the plan.
	serviceRead("GET /admin/service/plans/{id}/tasks", deps.handleAdminServicePlanTaskGET)
	serviceRead("GET /admin/service/plans/{id}/tasks/{childID}", deps.handleAdminServicePlanTaskGET)
	serviceWrite("POST /admin/service/plans/{id}/tasks", deps.handleAdminServicePlanTaskAdd)
	serviceWrite("POST /admin/service/plans/{id}/tasks/{childID}", deps.handleAdminServicePlanTaskUpdate)
	serviceWrite("POST /admin/service/plans/{id}/tasks/{childID}/delete", deps.handleAdminServicePlanTaskDelete)

	serviceWrite("POST /admin/service/equipment/{id}/plans", deps.handleAdminEquipmentPlanAssign)
	serviceWrite("POST /admin/service/equipment/{id}/plans/{childID}", deps.handleAdminEquipmentPlanUpdate)
	serviceWrite("POST /admin/service/equipment/{id}/plans/{childID}/end", deps.handleAdminEquipmentPlanEnd)

	// The cross-account cost report. Read-only, so finance — which holds
	// service:view and nothing else — can open the numbers it is meant to read.
	serviceRead("GET /admin/service/costs", deps.handleAdminServiceCosts)

	// Background job health. Admin-only: retrying a job re-runs real work,
	// including sending customer mail.
	adminMux.Handle("GET /admin/jobs", deps.requirePermission(auth.PermManageSystem, http.HandlerFunc(deps.handleAdminJobList)))
	adminMux.Handle("POST /admin/jobs/{id}/retry", deps.requirePermission(auth.PermManageSystem, http.HandlerFunc(deps.handleAdminJobRetry)))
	adminMux.Handle("POST /admin/jobs/{id}/dismiss", deps.requirePermission(auth.PermManageSystem, http.HandlerFunc(deps.handleAdminJobDismiss)))

	// The audit log. Every staff role holds auth.PermViewAudit today; the
	// gate is there so a new role must be given it.
	adminMux.Handle("GET /admin/audit", deps.requirePermission(auth.PermViewAudit, http.HandlerFunc(deps.handleAdminAuditList)))

	// Admin help
	adminMux.HandleFunc("GET /admin/help", deps.handleAdminHelpIndex)
	adminMux.HandleFunc("GET /admin/help/{slug}", deps.handleAdminHelpArticle)

	// Staff logout (requires session)
	adminMux.HandleFunc("POST /auth/staff/logout", deps.handleStaffLogout)

	// Dev/test route
	adminMux.HandleFunc("GET /admin/dev/error", func(w http.ResponseWriter, r *http.Request) {
		Error(w, r, errors.New("simulated server error for testing"))
	})

	// Mount admin mux behind session middleware
	mux.Handle("GET /admin/", deps.requireStaffSession(deps.withModules(deps.withAdminBadges(metrics.RecordRoute(adminMux)))))
	// Every admin write goes through this one mount, so refuseReadOnly here
	// keeps a viewer from changing anything, including through the many
	// write routes that check no permission. Sign-out is mounted below, apart.
	mux.Handle("POST /admin/{path...}", deps.requireStaffSession(refuseReadOnly(deps.withModules(deps.withAdminBadges(metrics.RecordRoute(adminMux))))))
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/", http.StatusMovedPermanently)
	})
	mux.Handle("POST /auth/staff/logout", deps.requireStaffSession(deps.withModules(deps.withAdminBadges(metrics.RecordRoute(adminMux)))))

	// The JSON API, for programs holding a staff API token (api_routes.go).
	deps.registerAPIRoutes(mux)

	// Webhooks
	mux.HandleFunc("POST /webhooks/stripe", deps.handleStripeWebhook)
	mux.HandleFunc("POST /webhooks/quickbooks", deps.handleQBWebhook)
	// Shippo can't send custom headers or sign payloads, so the auth secret
	// rides in the URL path; loggingMiddleware redacts it.
	mux.HandleFunc("POST /webhooks/shippo/{token}", deps.handleShippoWebhook)

	// Catch-all 404 for unmatched GET routes (branded error page)
	mux.HandleFunc("GET /", deps.handleNotFoundPage)

	// Apply middleware stack (outermost runs first)
	var handler http.Handler = metrics.RecordRoute(mux)
	handler = redirectTrailingSlash(mux, handler) // /page/ -> /page; see trailing_slash.go
	handler = boostedPages(handler)               // boosted navigation gets its <title>; see boosted_page.go
	handler = varyHXRequest(handler)              // partial vs full page; see vary.go
	handler = deps.withPromoBanners(handler)      // reads the session, so inside it
	// ?promo=CODE links; see promo_code.go. Inside the session too: whether a
	// link's code counts as applied depends on who is signed in.
	handler = capturePromoParam(handler, deps.linkOfferApplies)
	handler = deps.optionalCustomerSession(handler)
	handler = crossOriginProtection(handler)
	handler = maxBodySizeMiddleware(handler, 1<<20) // 1 MB limit, excludes /webhooks/
	handler = ratelimit.GlobalLimit(deps.RateLimiter, ratelimit.GlobalIPLimit, ratelimit.GlobalWindow)(handler)
	// Handler panics become a logged, counted 500 (recover.go). Outside the
	// limiter and the cross-origin check so a panic in either is caught too,
	// inside markAPIRequests so the answer to an API request is in JSON.
	handler = recoverPanics(handler)
	// Outside the limiter and the cross-origin check, so both answer an API
	// request in JSON.
	handler = markAPIRequests(handler)
	// Request logging sits outside the rate limiter so a rejected request is
	// still logged — a 429 previously left no trace at all — and inside the
	// request ID so that line carries request_id like every other line the
	// request emits.
	handler = loggingMiddleware(handler)
	handler = requestIDMiddleware(handler)
	handler = metrics.HTTPMiddleware(deps.Metrics)(handler)
	// Sentry wraps everything so it can recover panics from any middleware.
	// No-op when SENTRY_DSN is unset (the hub is a dummy).
	handler = sentryhttp.New(sentryhttp.Options{
		Repanic:         true,
		WaitForDelivery: false,
	}).Handle(handler)

	return handler
}

// crossOriginProtection rejects cross-origin state-changing browser requests —
// CSRF defence that does not require a token in every form.
//
// Until now the only defence was the session cookie's SameSite=Lax, which does
// withhold the cookie on cross-site POST and so does stop the classic attack.
// It was the whole defence though, resting on one cookie attribute, and
// Intuit's security review tests for CSRF explicitly. This adds a second,
// independent check: net/http's CrossOriginProtection reads Sec-Fetch-Site and
// falls back to comparing Origin against Host, refusing anything a browser
// labels cross-site — and also same-site, which means a sibling subdomain
// (rockabilly-roasting.angmar.dev) posting to an absolute URL here would be
// refused. Nothing does: every non-safe target in this app is a relative path,
// so forms post same-origin wherever they are served from.
//
// It deliberately does NOT break the server-to-server callers. A request
// carrying neither Sec-Fetch-Site nor Origin cannot have been made by a
// browser on some other site's behalf, so it is allowed through — which is
// what keeps the Stripe, Shippo and QuickBooks webhooks working. Safe methods
// (GET, HEAD, OPTIONS) are never checked, so the QuickBooks OAuth callback,
// which is a GET, is unaffected; it has its own signed state cookie anyway.
//
// A refused request to the JSON API is told so in the API's own error body.
func crossOriginProtection(next http.Handler) http.Handler {
	pages := http.NewCrossOriginProtection().Handler(next)
	apiProtection := http.NewCrossOriginProtection()
	apiProtection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Error(w, r, app.ErrPermissionDenied)
	}))
	apiPages := apiProtection.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if domain.IsAPIRequest(r.Context()) {
			apiPages.ServeHTTP(w, r)
			return
		}
		pages.ServeHTTP(w, r)
	})
}

// bodyLimitOverrides raises the default body cap for the handful of routes that
// stream file uploads through the app. Each entry must be at least as large as
// the limit the handler itself enforces, plus room for multipart framing —
// otherwise the middleware truncates the body first and the handler's own
// (friendlier) size error can never fire.
//
// Admin image uploads are absent on purpose: they presign a direct-to-R2 PUT, so
// the bytes never reach this server.
var bodyLimitOverrides = map[string]int64{
	// White-label label art. Handler cap is maxLabelImageBytes (10 MiB).
	"/wholesale/white-label": maxLabelImageBytes + (1 << 20),
	// Nameplate photos, read by the server and not only stored.
	"/admin/service/equipment/scan": maxNameplatePhotoBytes + (1 << 20),
}

// maxBodySizeMiddleware limits request body size for non-webhook routes.
// Webhook endpoints manage their own body limits via io.LimitReader; routes in
// bodyLimitOverrides get their own, larger ceiling.
func maxBodySizeMiddleware(next http.Handler, maxBytes int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/webhooks/") {
			limit := maxBytes
			if override, ok := bodyLimitOverrides[r.URL.Path]; ok {
				limit = override
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}
