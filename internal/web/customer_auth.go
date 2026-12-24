package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/platform/sessions"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

const customerCookieName = "hiri_customer"

// resolveCustomerSession validates the session cookie and resolves it to the
// account that owns the data, plus the acting additional login when the session
// belongs to one rather than to the account's primary sign-in.
//
// A customer_user session carries a customer_users.id in ActorID, NOT a
// customers.id — resolving it to the owning account here is what lets every
// downstream handler and store method keep scoping by customer as before.
//
// Returns ok=false for a missing, expired, or non-customer session; callers
// decide whether that means redirect or pass through anonymously.
func (d *Deps) resolveCustomerSession(r *http.Request, rawToken string) (*domain.Customer, *domain.CustomerUser, bool) {
	var (
		customer *domain.Customer
		user     *domain.CustomerUser
	)

	err := store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
		sess, txErr := d.AuthService.ValidateSession(r.Context(), tx, rawToken)
		if txErr != nil {
			return txErr
		}

		switch sess.ActorType {
		case domain.SessionActorTypeCustomer:
			customer, txErr = d.AuthService.GetCustomerByID(r.Context(), tx, sess.ActorID)
			return txErr

		case domain.SessionActorTypeCustomerUser:
			u, txErr := d.AuthService.GetCustomerUserByID(r.Context(), tx, sess.ActorID)
			if txErr != nil {
				return txErr
			}
			user = u
			customer, txErr = d.AuthService.GetCustomerByID(r.Context(), tx, u.CustomerID)
			return txErr

		default:
			// A staff session presented on the customer cookie. Leave customer
			// nil so the caller treats it as unauthenticated.
			return nil
		}
	})

	if err != nil || customer == nil {
		return nil, nil, false
	}
	return customer, user, true
}

// customerContext puts the resolved account — and the acting additional login,
// when there is one — into the request context.
func customerContext(r *http.Request, customer *domain.Customer, user *domain.CustomerUser) context.Context {
	ctx := auth.WithCustomer(r.Context(), customer)
	if user != nil {
		ctx = auth.WithCustomerUser(ctx, user)
	}
	return ctx
}

// clearCustomerCookie expires a stale or unusable session cookie so we do not
// re-validate it on every subsequent request, and takes the wholesale cart
// cookie with it.
//
// The cart is device-scoped rather than session-scoped, so on its own it
// outlives whoever built it. Everything that ends a session goes through here
// — both logouts, the self-revoke, and the three stale-cookie clears in the
// middleware — which makes this the one place that has to remember. The other
// half of the rule lives at the sign-in handlers, which drop the cart cookie
// before writing a new session: see newCustomerSessionCookie.
func clearCustomerCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     customerCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
	})
	clearWholesaleCartCookie(w)
}

// newCustomerSessionCookie writes the session cookie for a customer who has
// just authenticated, first discarding any wholesale cart left on the device.
//
// The discard is the point. A buyer who runs two companies signs in as the
// second one straight from the switch-account form, and without this the first
// company's cart cookie rides along into the new session: their half-built
// order turns up in the other company's portal, priced for a customer who is no
// longer the one signed in. Carts are not re-authorized at checkout — only
// re-priced — so a line one account can see and another cannot would otherwise
// cross with it.
func newCustomerSessionCookie(w http.ResponseWriter, secure bool, token string, maxAge time.Duration, sameSite http.SameSite) {
	clearWholesaleCartCookie(w)
	http.SetCookie(w, &http.Cookie{
		Name:     customerCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: true,
		SameSite: sameSite,
		Secure:   secure,
	})
}

// requireCustomerSession validates a customer session from the cookie.
// On failure, redirects to the customer login page.
func (d *Deps) requireCustomerSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Nothing behind a session may be cached: these pages carry order
		// history, customer addresses, and in the admin's case the settings
		// that govern the shop. Set here rather than per handler so a route
		// added tomorrow inherits it — Intuit's security requirements ask for
		// no-store on authenticated pages, and a handler that forgets it is
		// exactly the kind of omission nobody notices.
		denyCaching(w)

		cookie, err := r.Cookie(customerCookieName)
		if err != nil || cookie.Value == "" {
			http.Redirect(w, r, wholesaleLoginWithReturn(r), http.StatusSeeOther)
			return
		}

		customer, user, ok := d.resolveCustomerSession(r, cookie.Value)
		if !ok {
			clearCustomerCookie(w)
			http.Redirect(w, r, wholesaleLoginWithReturn(r), http.StatusSeeOther)
			return
		}

		next.ServeHTTP(w, r.WithContext(customerContext(r, customer, user)))
	})
}

// wholesaleLoginWithReturn builds the login URL carrying the page the customer
// was actually trying to reach, so an expired session (or a deep link clicked
// from an email) resumes where it left off instead of dumping them on the
// portal. Only GETs round-trip: replaying a POST after login would re-submit
// something the customer never re-confirmed.
func wholesaleLoginWithReturn(r *http.Request) string {
	if r.Method != http.MethodGet || r.URL.Path == "" {
		return "/wholesale/login"
	}
	return "/wholesale/login?redirect=" + url.QueryEscape(r.URL.RequestURI())
}

// optionalCustomerSession loads the customer into context if a valid session
// cookie is present, but never blocks or redirects. Use this on public
// storefront routes so layouts can reflect logged-in state. Stale or invalid
// cookies are cleared so we don't keep re-validating them on every request.
func (d *Deps) optionalCustomerSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The API has no customers: a stray storefront cookie on an API
		// request costs nothing.
		if domain.IsAPIRequest(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(customerCookieName)
		if err != nil || cookie.Value == "" {
			next.ServeHTTP(w, r)
			return
		}

		customer, user, ok := d.resolveCustomerSession(r, cookie.Value)
		if !ok {
			clearCustomerCookie(w)
			next.ServeHTTP(w, r)
			return
		}

		next.ServeHTTP(w, r.WithContext(customerContext(r, customer, user)))
	})
}

// requireRetailCustomer validates that the request has an authenticated retail customer.
// Unauthenticated requests redirect to /account/login with a ?next= return URL.
// Wholesale customers are redirected to /wholesale/portal.
func (d *Deps) requireRetailCustomer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Account pages carry order history and addresses. Set before any
		// redirect: http.Redirect writes the header block, so a Set after it
		// is lost. See requireCustomerSession for the full reasoning.
		denyCaching(w)

		cookie, err := r.Cookie(customerCookieName)
		if err != nil || cookie.Value == "" {
			returnTo := url.QueryEscape(r.URL.Path)
			http.Redirect(w, r, "/account/login?next="+returnTo, http.StatusSeeOther)
			return
		}

		customer, user, ok := d.resolveCustomerSession(r, cookie.Value)
		if !ok {
			clearCustomerCookie(w)
			returnTo := url.QueryEscape(r.URL.Path)
			http.Redirect(w, r, "/account/login?next="+returnTo, http.StatusSeeOther)
			return
		}

		// Additional logins only exist on wholesale accounts, so this also
		// bounces them to the portal.
		if customer.AccountType == domain.AccountTypeWholesale {
			http.Redirect(w, r, "/wholesale/portal", http.StatusSeeOther)
			return
		}

		next.ServeHTTP(w, r.WithContext(customerContext(r, customer, user)))
	})
}

// requireApprovedWholesale wraps requireCustomerSession and additionally
// checks that the customer is an approved wholesale account.
func (d *Deps) requireApprovedWholesale(next http.Handler) http.Handler {
	return d.requireCustomerSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		customer, ok := auth.CustomerFromContext(r.Context())
		if !ok {
			http.Redirect(w, r, "/wholesale/login", http.StatusSeeOther)
			return
		}

		if customer.AccountType != domain.AccountTypeWholesale {
			http.Error(w, "wholesale account required", http.StatusForbidden)
			return
		}

		if customer.WholesaleStatus == nil || *customer.WholesaleStatus != domain.WholesaleStatusApproved {
			// Show a specific page for pending/suspended wholesale customers.
			if customer.WholesaleStatus != nil && *customer.WholesaleStatus == domain.WholesaleStatusPending {
				storefront.WholesalePending().Render(r.Context(), w) //nolint:errcheck
				return
			}
			storefront.WholesaleSuspended().Render(r.Context(), w) //nolint:errcheck
			return
		}

		next.ServeHTTP(w, r)
	}))
}

// customerActor builds an Actor from the authenticated customer in context.
//
// ID is always the ACCOUNT, never the acting additional login, so every
// existing per-account audit query keeps working unchanged. When a teammate is
// acting, their address becomes the actor name — that is the only field that
// distinguishes "who did this" once several people share one account.
func customerActor(r *http.Request) app.Actor {
	customer, ok := auth.CustomerFromContext(r.Context())
	if !ok {
		return app.Actor{Type: domain.AuditActorTypeCustomer, Name: "unknown"}
	}
	name := customer.Email
	if user, ok := auth.CustomerUserFromContext(r.Context()); ok {
		name = user.Email
	}
	return app.Actor{
		Type: domain.AuditActorTypeCustomer,
		ID:   &customer.ID,
		Name: name,
	}
}

// --- Account (retail magic link) handlers ---

func (d *Deps) handleAccountLoginPage(w http.ResponseWriter, r *http.Request) {
	// If already logged in, redirect.
	cookie, err := r.Cookie(customerCookieName)
	if err == nil && cookie.Value != "" {
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	props := storefront.AccountLoginProps{
		Next: r.URL.Query().Get("next"),
	}
	if IsHTMX(r) {
		storefront.AccountLoginContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.AccountLoginPage(props).Render(r.Context(), w) //nolint:errcheck
}

// safeNextOr returns next if it is a safe local path (starts with "/" but not "//"),
// otherwise returns fallback. Prevents open-redirect attacks.
func safeNextOr(next, fallback string) string {
	if strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
		return next
	}
	return fallback
}

// renderLogin renders the login page (htmx-aware).
func renderLogin(w http.ResponseWriter, r *http.Request, props storefront.AccountLoginProps) {
	if IsHTMX(r) {
		storefront.AccountLoginContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.AccountLoginPage(props).Render(r.Context(), w) //nolint:errcheck
}

func (d *Deps) handleAccountLoginRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	email := r.FormValue("email")
	next := r.FormValue("next")

	if email == "" {
		renderLogin(w, r, storefront.AccountLoginProps{Error: "Please enter your email address.", Next: next})
		return
	}

	password := r.FormValue("password")
	if password != "" {
		// Password login path.
		ip := ratelimit.ClientIP(r)
		ua := r.UserAgent()
		var rawToken string
		err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			var txErr error
			_, rawToken, txErr = d.AuthService.CustomerLogin(ctx, tx, email, password, false /*rememberMe*/, &ip, &ua)
			return txErr
		})
		if err != nil {
			// Generic error for all failures — no enumeration, no wholesale-aware branching.
			renderLogin(w, r, storefront.AccountLoginProps{Error: "Invalid email or password.", Email: email, Next: next})
			return
		}

		// Reset rate limit counters on successful login.
		_ = d.RateLimiter.Reset(ctx, ratelimit.AuthIPKey(ratelimit.AuthScopeRetail, ratelimit.ClientIP(r)))
		_ = d.RateLimiter.Reset(ctx, ratelimit.AuthIdentifierKey(ratelimit.AuthScopeLoginGuess, ratelimit.HashIdentifier(domain.NormalizeEmail(email))))

		// SameSite=Strict for password logins (not a cross-site redirect from email).
		newCustomerSessionCookie(w, d.SecureCookies, rawToken, sessions.CustomerSessionDuration, http.SameSiteStrictMode)

		redirectTo := safeNextOr(next, "/account")
		if IsHTMX(r) {
			w.Header().Set("HX-Redirect", redirectTo)
			return
		}
		http.Redirect(w, r, redirectTo, http.StatusSeeOther)
		return
	}

	// Magic-link path (no password supplied). Always return a generic success
	// message to prevent email enumeration.
	successMsg := "If you have an account, check your email for a sign-in link."

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		customer, txErr := d.CustomerService.GetCustomerByEmail(ctx, tx, email)
		if txErr != nil {
			if errors.Is(txErr, app.ErrCustomerNotFound) {
				return nil // Silently succeed — no enumeration
			}
			return txErr
		}

		rawToken, txErr := d.AuthService.CreateMagicLinkToken(ctx, tx, customer.ID)
		if txErr != nil {
			return txErr
		}

		// Enqueue email send job in the same transaction.
		_, txErr = d.RiverClient.InsertTx(ctx, tx, jobs.MagicLinkSendArgs{
			CustomerID: customer.ID,
			RawToken:   rawToken,
			Next:       next,
		}, nil)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	renderLogin(w, r, storefront.AccountLoginProps{Success: successMsg})
}

// renderForgotPassword renders the forgot-password page (htmx-aware).
func renderForgotPassword(w http.ResponseWriter, r *http.Request, props storefront.AccountForgotPasswordProps) {
	if IsHTMX(r) {
		storefront.AccountForgotPasswordContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.AccountForgotPasswordPage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleAccountForgotPasswordPage renders the public forgot-password form.
func (d *Deps) handleAccountForgotPasswordPage(w http.ResponseWriter, r *http.Request) {
	renderForgotPassword(w, r, storefront.AccountForgotPasswordProps{})
}

// handleAccountForgotPassword mints a setup token for the matching customer and
// enqueues a reset email. Works for any customer (retail or wholesale) — the
// emailed link lands on the generic /account/password-setup page. Always returns
// a generic success message to prevent email enumeration; a non-matching email
// silently succeeds. Mirrors the magic-link branch of handleAccountLoginRequest.
func (d *Deps) handleAccountForgotPassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	email := r.FormValue("email")

	if email == "" {
		renderForgotPassword(w, r, storefront.AccountForgotPasswordProps{Error: "Please enter your email address."})
		return
	}

	successMsg := "If you have an account, we've emailed you a link to set your password."

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		customer, txErr := d.CustomerService.GetCustomerByEmail(ctx, tx, email)
		if txErr != nil {
			if errors.Is(txErr, app.ErrCustomerNotFound) {
				return nil // Silently succeed — no enumeration
			}
			return txErr
		}

		rawToken, txErr := d.AuthService.CreateSetupToken(ctx, tx, customer.ID)
		if txErr != nil {
			return txErr
		}

		// Enqueue email send job in the same transaction.
		_, txErr = d.RiverClient.InsertTx(ctx, tx, jobs.PasswordResetSendArgs{
			CustomerID: customer.ID,
			RawToken:   rawToken,
		}, nil)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	renderForgotPassword(w, r, storefront.AccountForgotPasswordProps{Success: successMsg})
}

// handleAccountSecurity renders the security / password management page.
func (d *Deps) handleAccountSecurity(w http.ResponseWriter, r *http.Request) {
	customer, ok := auth.CustomerFromContext(r.Context())
	if !ok {
		// Should not happen — middleware guarantees this. Defensive.
		http.Redirect(w, r, "/account/login", http.StatusSeeOther)
		return
	}
	props := storefront.AccountSecurityProps{
		Customer:     customer,
		HasPassword:  customer.PasswordHash != nil,
		InitialSetup: r.URL.Query().Get("initial") == "1",
	}
	if r.URL.Query().Get("verify_sent") == "1" {
		props.Success = "Verification email sent — check your inbox."
	}
	if IsHTMX(r) {
		storefront.AccountSecurityContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.AccountSecurityPage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleAccountVerifyEmailSend creates a magic-link token for the
// authenticated customer and enqueues an email-verification message. The
// underlying token is a magic link — redeeming it both verifies the email
// and creates a session — but the email copy is framed around verification.
func (d *Deps) handleAccountVerifyEmailSend(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	customer, ok := auth.CustomerFromContext(ctx)
	if !ok {
		http.Redirect(w, r, "/account/login", http.StatusSeeOther)
		return
	}

	// Already verified — bounce back without enqueuing anything.
	if customer.EmailVerified {
		http.Redirect(w, r, "/account/security", http.StatusSeeOther)
		return
	}

	next := r.FormValue("next")

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		rawToken, txErr := d.AuthService.CreateMagicLinkToken(ctx, tx, customer.ID)
		if txErr != nil {
			return txErr
		}
		_, txErr = d.RiverClient.InsertTx(ctx, tx, jobs.EmailVerifySendArgs{
			CustomerID: customer.ID,
			RawToken:   rawToken,
			Next:       next,
		}, nil)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	redirectTo := "/account/security?verify_sent=1"
	if IsHTMX(r) {
		w.Header().Set("HX-Redirect", redirectTo)
		return
	}
	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}

// handleAccountPasswordSet sets a first-time password for an authenticated customer.
// No current-password check — the live session is the credential.
func (d *Deps) handleAccountPasswordSet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	customer, ok := auth.CustomerFromContext(ctx)
	if !ok {
		http.Redirect(w, r, "/account/login", http.StatusSeeOther)
		return
	}
	newPassword := r.FormValue("new_password")

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.AuthService.SetPassword(ctx, tx, customer.ID, newPassword, customerActor(r))
	})

	if err != nil {
		props := storefront.AccountSecurityProps{
			Customer:    customer,
			HasPassword: customer.PasswordHash != nil,
		}
		if errors.Is(err, app.ErrPasswordTooShort) {
			props.Error = "Password must be at least 10 characters."
		} else {
			Error(w, r, err)
			return
		}
		if IsHTMX(r) {
			storefront.AccountSecurityContent(props).Render(ctx, w) //nolint:errcheck
			return
		}
		storefront.AccountSecurityPage(props).Render(ctx, w) //nolint:errcheck
		return
	}

	// Success — re-render with HasPassword=true so the form switches to the change variant.
	props := storefront.AccountSecurityProps{
		Customer:    customer,
		HasPassword: true,
		Success:     "Password set. You can now sign in with your password.",
	}
	if IsHTMX(r) {
		storefront.AccountSecurityContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.AccountSecurityPage(props).Render(ctx, w) //nolint:errcheck
}

// handleAccountPasswordChange updates an existing password after verifying the current one.
func (d *Deps) handleAccountPasswordChange(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	customer, ok := auth.CustomerFromContext(ctx)
	if !ok {
		http.Redirect(w, r, "/account/login", http.StatusSeeOther)
		return
	}
	currentPassword := r.FormValue("current_password")
	newPassword := r.FormValue("new_password")

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.AuthService.ChangePassword(ctx, tx, customer.ID, currentPassword, newPassword, customerActor(r))
	})

	if err != nil {
		props := storefront.AccountSecurityProps{
			Customer:    customer,
			HasPassword: customer.PasswordHash != nil,
		}
		switch {
		case errors.Is(err, app.ErrInvalidCredentials):
			props.Error = "Current password is incorrect."
		case errors.Is(err, app.ErrPasswordTooShort):
			props.Error = "Password must be at least 10 characters."
		default:
			Error(w, r, err)
			return
		}
		if IsHTMX(r) {
			storefront.AccountSecurityContent(props).Render(ctx, w) //nolint:errcheck
			return
		}
		storefront.AccountSecurityPage(props).Render(ctx, w) //nolint:errcheck
		return
	}

	// Success — re-render with success flash.
	props := storefront.AccountSecurityProps{
		Customer:    customer,
		HasPassword: true,
		Success:     "Password updated.",
	}
	if IsHTMX(r) {
		storefront.AccountSecurityContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.AccountSecurityPage(props).Render(ctx, w) //nolint:errcheck
}

func (d *Deps) handleAccountMagicRedeem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rawToken := r.URL.Query().Get("token")

	if rawToken == "" {
		storefront.MagicLinkExpiredPage().Render(ctx, w) //nolint:errcheck
		return
	}

	ip := ratelimit.ClientIP(r)
	ua := r.UserAgent()

	var sessionToken string
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		_, sessionToken, txErr = d.AuthService.RedeemMagicLink(ctx, tx, rawToken, &ip, &ua)
		return txErr
	})
	if err != nil {
		if errors.Is(err, app.ErrMagicLinkExpired) {
			storefront.MagicLinkExpiredPage().Render(ctx, w) //nolint:errcheck
			return
		}
		Error(w, r, err)
		return
	}

	// Lax (not Strict) so the cookie attaches on the redirect that follows the
	// cross-site click from the email — Strict would drop the cookie on the
	// immediate hop to /account and bounce the user back to login.
	newCustomerSessionCookie(w, d.SecureCookies, sessionToken, app.MagicLinkSessionDuration, http.SameSiteLaxMode)

	redirectTo := safeNextOr(r.URL.Query().Get("next"), "/account")

	if IsHTMX(r) {
		w.Header().Set("HX-Redirect", redirectTo)
		return
	}
	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}

func (d *Deps) handleAccountLogout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(customerCookieName)
	if err == nil && cookie.Value != "" {
		if actor := customerActor(r); actor.ID != nil {
			_ = store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
				sess, txErr := d.AuthService.ValidateSession(r.Context(), tx, cookie.Value)
				if txErr != nil {
					return txErr
				}
				return d.AuthService.Logout(r.Context(), tx, sess.ID, *actor.ID, actor.Name, domain.AuditActorTypeCustomer)
			})
		}
	}

	clearCustomerCookie(w)

	if IsHTMX(r) {
		w.Header().Set("HX-Redirect", "/")
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// handleAccountPasswordSetupPage renders the public password-setup page using
// the token from the email link. Reuses the wholesale setup-token mechanism but
// presents a retail-branded page and redirects to /account/login on success.
func (d *Deps) handleAccountPasswordSetupPage(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		http.Redirect(w, r, "/account/login", http.StatusSeeOther)
		return
	}
	props := storefront.AccountPasswordSetupProps{Token: token}
	if IsHTMX(r) {
		storefront.AccountPasswordSetupContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.AccountPasswordSetupPage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleAccountPasswordSetup consumes the setup token and writes the new
// password. Token is single-use and expires after 72 hours.
func (d *Deps) handleAccountPasswordSetup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token := r.FormValue("token")
	password := r.FormValue("password")
	passwordConfirm := r.FormValue("password_confirm")

	renderErr := func(msg string) {
		props := storefront.AccountPasswordSetupProps{Token: token, Error: msg}
		if IsHTMX(r) {
			storefront.AccountPasswordSetupContent(props).Render(ctx, w) //nolint:errcheck
			return
		}
		storefront.AccountPasswordSetupPage(props).Render(ctx, w) //nolint:errcheck
	}

	if token == "" {
		http.Redirect(w, r, "/account/login", http.StatusSeeOther)
		return
	}

	if password != passwordConfirm {
		renderErr("Passwords do not match.")
		return
	}

	if len(password) < 10 {
		renderErr("Password must be at least 10 characters.")
		return
	}

	var customer *domain.Customer
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		customer, txErr = d.AuthService.SetPasswordWithToken(ctx, tx, token, password)
		return txErr
	})
	if err != nil {
		if errors.Is(err, app.ErrSetupTokenExpired) {
			renderErr("This link has expired or has already been used. Ask us to send a fresh one.")
			return
		}
		if errors.Is(err, app.ErrPasswordTooShort) {
			renderErr("Password must be at least 10 characters.")
			return
		}
		Error(w, r, err)
		return
	}

	// Redeeming the emailed token proves the reader owns the address, so the
	// sign-in attempts it took to get here should not count against the new
	// password. Per-account counters only (password guesses and emails sent):
	// the IP counters stay, since anyone can reset their own account and that
	// must not buy fresh guesses at somebody else's.
	emailKey := ratelimit.HashIdentifier(domain.NormalizeEmail(customer.Email))
	for _, scope := range []string{ratelimit.AuthScopeLoginGuess, ratelimit.AuthScopeRetail} {
		_ = d.RateLimiter.Reset(ctx, ratelimit.AuthIdentifierKey(scope, emailKey))
	}

	// Send each customer to the form they actually sign in on. Wholesale
	// buyers used to land on the retail login, a different rate-limit bucket
	// and a different flow, straight after resetting.
	loginURL := "/account/login"
	if customer.AccountType == domain.AccountTypeWholesale {
		loginURL = "/wholesale/login"
	}

	props := storefront.AccountPasswordSetupProps{Success: true, LoginURL: loginURL}
	if IsHTMX(r) {
		storefront.AccountPasswordSetupContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.AccountPasswordSetupPage(props).Render(ctx, w) //nolint:errcheck
}

// --- Wholesale Login / Logout handlers ---

// wholesaleAccountLabel is how a buyer recognizes which of their accounts a
// session belongs to: the company name, falling back to the contact's name and
// then the email. Kept here rather than on domain.Customer because it exists
// for one line of copy on the sign-in page.
func wholesaleAccountLabel(c *domain.Customer) string {
	if c == nil {
		return ""
	}
	if c.CompanyName != nil && strings.TrimSpace(*c.CompanyName) != "" {
		return strings.TrimSpace(*c.CompanyName)
	}
	if name := strings.TrimSpace(c.FirstName + " " + c.LastName); name != "" {
		return name
	}
	return c.Email
}

// handleWholesaleLoginPage renders the wholesale sign-in form. A customer who
// already has a working session is sent on to the portal instead — except when
// they arrive with ?switch=1, which is how somebody who runs two businesses
// asks for the form on purpose. That escape hatch matters: buyers with an
// account per company have no other way to reach this page, and a blind
// redirect drops them back into the account they were trying to leave.
//
// The cookie is validated rather than merely sniffed. A stale or unusable one
// used to bounce the buyer to the portal, which then cleared it and sent them
// back here — a lap through two redirects to arrive where they started.
func (d *Deps) handleWholesaleLoginPage(w http.ResponseWriter, r *http.Request) {
	var signedInAs string
	if cookie, err := r.Cookie(customerCookieName); err == nil && cookie.Value != "" {
		customer, _, ok := d.resolveCustomerSession(r, cookie.Value)
		switch {
		case !ok:
			clearCustomerCookie(w)
		case r.URL.Query().Get("switch") != "1":
			http.Redirect(w, r, safeNextOr(r.URL.Query().Get("redirect"), "/wholesale/portal"), http.StatusSeeOther)
			return
		default:
			signedInAs = wholesaleAccountLabel(customer)
		}
	}

	props := storefront.WholesaleLoginProps{
		Redirect:   safeNextOr(r.URL.Query().Get("redirect"), ""),
		SignedInAs: signedInAs,
	}
	if IsHTMX(r) {
		storefront.WholesaleLoginContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.WholesaleLoginPage(props).Render(r.Context(), w) //nolint:errcheck
}

func (d *Deps) handleWholesaleLogin(w http.ResponseWriter, r *http.Request) {
	email := r.FormValue("email")
	password := r.FormValue("password")
	rememberMe := r.FormValue("remember_me") == "on"

	if email == "" || password == "" {
		props := storefront.WholesaleLoginProps{
			Error:    "Email and password are required.",
			Email:    email,
			Redirect: safeNextOr(r.URL.Query().Get("redirect"), ""),
		}
		if IsHTMX(r) {
			storefront.WholesaleLoginContent(props).Render(r.Context(), w) //nolint:errcheck
			return
		}
		storefront.WholesaleLoginPage(props).Render(r.Context(), w) //nolint:errcheck
		return
	}

	ip := ratelimit.ClientIP(r)
	ua := r.UserAgent()

	var rawToken string

	err := store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
		var txErr error
		_, rawToken, txErr = d.AuthService.CustomerLogin(r.Context(), tx, email, password, rememberMe, &ip, &ua)
		return txErr
	})
	if err != nil {
		props := storefront.WholesaleLoginProps{
			Error:    "Invalid email or password.",
			Email:    email,
			Redirect: safeNextOr(r.URL.Query().Get("redirect"), ""),
		}
		if IsHTMX(r) {
			storefront.WholesaleLoginContent(props).Render(r.Context(), w) //nolint:errcheck
			return
		}
		storefront.WholesaleLoginPage(props).Render(r.Context(), w) //nolint:errcheck
		return
	}

	// Reset rate limit counters on successful login.
	_ = d.RateLimiter.Reset(r.Context(), ratelimit.AuthIPKey(ratelimit.AuthScopeWholesale, ratelimit.ClientIP(r)))
	_ = d.RateLimiter.Reset(r.Context(), ratelimit.AuthIdentifierKey(ratelimit.AuthScopeLoginGuess, ratelimit.HashIdentifier(domain.NormalizeEmail(email))))

	duration := sessions.CustomerSessionDuration
	if rememberMe {
		duration = sessions.CustomerRememberMeDuration
	}

	newCustomerSessionCookie(w, d.SecureCookies, rawToken, duration, http.SameSiteStrictMode)

	redirect := safeNextOr(r.URL.Query().Get("redirect"), "/wholesale/portal")
	if IsHTMX(r) {
		w.Header().Set("HX-Redirect", redirect)
		return
	}
	http.Redirect(w, r, redirect, http.StatusSeeOther)
}

func (d *Deps) handleWholesaleLogout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(customerCookieName)
	if err == nil && cookie.Value != "" {
		if actor := customerActor(r); actor.ID != nil {
			_ = store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
				sess, txErr := d.AuthService.ValidateSession(r.Context(), tx, cookie.Value)
				if txErr != nil {
					return txErr
				}
				return d.AuthService.Logout(r.Context(), tx, sess.ID, *actor.ID, actor.Name, domain.AuditActorTypeCustomer)
			})
		}
	}

	// clearCustomerCookie drops the wholesale cart along with the session.
	clearCustomerCookie(w)

	// Signing out is usually the end of a visit, so the storefront home page is
	// the right landing. The exception is the switch-account flow, which posts
	// redirect=/wholesale/login: there the buyer is halfway through swapping
	// companies, and dropping them on the home page makes them go hunt for the
	// sign-in form they were just looking at.
	dest := safeNextOr(r.FormValue("redirect"), "/")

	if IsHTMX(r) {
		w.Header().Set("HX-Redirect", dest)
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}
