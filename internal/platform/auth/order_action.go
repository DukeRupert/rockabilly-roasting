package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrInvalidOrderActionToken is returned when a token is malformed, carries
	// an unexpected purpose, or fails signature verification. All three report
	// identically so a probe cannot learn which order IDs exist.
	ErrInvalidOrderActionToken = errors.New("invalid order action token")

	// ErrOrderActionTokenExpired is returned for a correctly signed token past
	// its expiry. Distinguished from the invalid case on purpose: the signature
	// proves the link was genuinely ours, so the customer can safely be told it
	// simply aged out rather than being shown a generic failure.
	ErrOrderActionTokenExpired = errors.New("order action token expired")
)

// OrderActionPurpose scopes a token to exactly one operation. It travels inside
// the signed payload, so a token minted for one action cannot be edited into
// another.
type OrderActionPurpose string

// OrderActionSwitchToPickup authorizes moving a local-delivery order to pickup.
const OrderActionSwitchToPickup OrderActionPurpose = "pickup"

// OrderActionUndoSkip authorizes putting a skipped subscription back on its
// previous schedule. The signed payload is a resource UUID and the purpose is
// what says which kind of resource it names — this one carries a subscription
// ID rather than an order ID, and a token minted for one purpose can never be
// replayed against the other.
const OrderActionUndoSkip OrderActionPurpose = "undo_skip"

// OrderActionUpdateCard authorizes opening a payment-method-update session for
// the customer behind a past-due subscription. Like OrderActionUndoSkip it
// carries a subscription ID rather than an order ID.
//
// This is the most sensitive of the three purposes, because it hands the holder
// a session on Stripe. Two things keep it narrow and both are load-bearing: the
// session is created through Provider.CreatePaymentMethodUpdateSession, which
// Stripe scopes to the card form alone (no billing history, no invoices), and
// the handler refuses unless the subscription's customer has one past_due —
// not necessarily the one the token names, since one link goes out for a whole
// box and the card it changes is the customer's. The token is not
// a login and must never gate anything that reveals customer data.
//
// It shares DefaultOrderActionTTL deliberately: the dunning ladder runs 14 days
// and the first email goes out on day zero, so a shorter TTL would kill that
// link while the subscription was still recoverable. The link can outlive its
// own subscription's trouble: it opens while any of the customer's
// subscriptions is past due, until the TTL runs out.
const OrderActionUpdateCard OrderActionPurpose = "update_card"

// OrderActionServiceNotice lets a client read one maintenance notice and answer
// it. It names a notice ID. The page shows their own machines and site and
// nothing else about the account, and the worst a forwarded link can do is ask
// for a visit, which a person then arranges by phone.
const OrderActionServiceNotice OrderActionPurpose = "service_notice"

// OrderActionServiceJob lets an outside technician read one job: the machines,
// the site, and the client's name and phone number. That is customer data, so
// this is the exception to the rule on OrderActionSigner, and three things keep
// it narrow. It carries the notice's job key rather than its ID, so reassigning
// the job kills the link; the page is read-only; and it refuses a technician
// who has been deactivated.
const OrderActionServiceJob OrderActionPurpose = "service_job"

// OrderActionViewConfirmation marks the browser that just paid for an order,
// so the confirmation page may show that buyer their own email address,
// referral link and the "where did you hear about us" question. It names an
// order ID.
//
// Unlike the other purposes it is never emailed and never put in a URL: the
// server sets it as an HttpOnly cookie on the response to the buyer's own
// payment, with ConfirmationViewTTL, signed through SignFor. The
// order-number URL alone shows only the generic page. That is what keeps the
// warning below true for links: a forwarded email carries no such token.
const OrderActionViewConfirmation OrderActionPurpose = "view_confirmation"

// ConfirmationViewTTL is how long the buyer's browser can reopen its own
// confirmation page with the personal parts showing.
const ConfirmationViewTTL = 24 * time.Hour

// OrderActionSigner mints and verifies the tokens behind one-click order links
// in transactional email.
//
// These are stateless HMACs for the same reason unsubscribe links are (see
// UnsubscribeSigner) — no row per order per send — but with one deliberate
// difference: they carry an expiry. An unsubscribe link should work for as long
// as the mail exists; a link that *mutates an order* should not still be live in
// a forwarded inbox months later.
//
// The order ID travels in the clear and the HMAC is what makes the link
// unforgeable. This authorizes one narrow, reversible change to one order and
// must never be treated as proof of identity: it does not sign the holder in,
// and it must not gate anything that reveals customer data beyond the order
// number it already names.
type OrderActionSigner struct {
	secret []byte
	ttl    time.Duration
}

// DefaultOrderActionTTL is how long an emailed order-action link stays valid.
// Two weeks comfortably outlives the few days between placing an order and its
// delivery run, while keeping the link from being useful indefinitely. The
// real guard is the order's own state — a fulfilled order refuses the switch
// regardless of how fresh the token is.
const DefaultOrderActionTTL = 14 * 24 * time.Hour

// NewOrderActionSigner returns a signer for the given secret. An empty secret
// yields a disabled signer: callers check Enabled() and omit the link rather
// than emailing one that can never be verified.
func NewOrderActionSigner(secret string) *OrderActionSigner {
	if strings.TrimSpace(secret) == "" {
		return &OrderActionSigner{}
	}
	return &OrderActionSigner{secret: []byte(secret), ttl: DefaultOrderActionTTL}
}

// Enabled reports whether a secret is configured.
func (s *OrderActionSigner) Enabled() bool { return s != nil && len(s.secret) > 0 }

// Sign returns an opaque token authorizing purpose on resourceID (the order or
// subscription the purpose names), expiring DefaultOrderActionTTL after
// issuedAt. Returns "" when the signer is disabled.
func (s *OrderActionSigner) Sign(purpose OrderActionPurpose, resourceID uuid.UUID, issuedAt time.Time) string {
	if !s.Enabled() {
		return ""
	}
	expiry := issuedAt.Add(s.ttl).Unix()
	payload := string(purpose) + ":" + resourceID.String() + ":" + strconv.FormatInt(expiry, 10)
	return payload + "." + s.mac(payload)
}

// SignFor is Sign with its own lifetime, for a purpose that must not live as
// long as an emailed link (OrderActionViewConfirmation). The expiry is inside
// the signed payload, so Verify needs nothing extra.
func (s *OrderActionSigner) SignFor(purpose OrderActionPurpose, resourceID uuid.UUID, issuedAt time.Time, ttl time.Duration) string {
	if !s.Enabled() {
		return ""
	}
	expiry := issuedAt.Add(ttl).Unix()
	payload := string(purpose) + ":" + resourceID.String() + ":" + strconv.FormatInt(expiry, 10)
	return payload + "." + s.mac(payload)
}

// Verify checks a token's signature, purpose, and expiry, returning the resource
// it authorizes. now is passed in so expiry is testable and so a single request
// judges every token against one clock.
func (s *OrderActionSigner) Verify(token string, purpose OrderActionPurpose, now time.Time) (uuid.UUID, error) {
	if !s.Enabled() {
		return uuid.Nil, ErrInvalidOrderActionToken
	}
	// SplitN, not Split: an attacker-supplied extra "." must not shift which
	// segment is treated as the signature.
	parts := strings.SplitN(token, ".", 2)
	if len(parts) != 2 {
		return uuid.Nil, ErrInvalidOrderActionToken
	}
	payload, sig := parts[0], parts[1]

	// Verify before parsing anything, so malformed payloads and bad signatures
	// take the same path and cost the same.
	if !hmac.Equal([]byte(sig), []byte(s.mac(payload))) {
		return uuid.Nil, ErrInvalidOrderActionToken
	}

	fields := strings.Split(payload, ":")
	if len(fields) != 3 {
		return uuid.Nil, ErrInvalidOrderActionToken
	}
	if OrderActionPurpose(fields[0]) != purpose {
		return uuid.Nil, ErrInvalidOrderActionToken
	}
	resourceID, err := uuid.Parse(fields[1])
	if err != nil {
		return uuid.Nil, ErrInvalidOrderActionToken
	}
	expiry, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return uuid.Nil, ErrInvalidOrderActionToken
	}
	if now.After(time.Unix(expiry, 0)) {
		return uuid.Nil, ErrOrderActionTokenExpired
	}
	return resourceID, nil
}

func (s *OrderActionSigner) mac(payload string) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
