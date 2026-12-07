package ratelimit

import "time"

// Limits for the JSON API. The global per-IP limit applies to it as to
// everything else; these sit inside the API's gate.
const (
	// APITokenLimit is what one token may ask in APITokenWindow, counted
	// once the token is known.
	APITokenLimit  = 120
	APITokenWindow = time.Minute
	// APIAuthFailIPLimit is how many failed authentications an address may
	// make in APIAuthFailWindow. Every attempt is counted and a success
	// released, as the staff sign-in does, so only failures stay counted.
	APIAuthFailIPLimit = 10
	APIAuthFailWindow  = 15 * time.Minute
)

// APITokenKey is a token's counter, by the token's id (never its secret).
func APITokenKey(tokenID string) string { return "api:token:" + tokenID }

// APIAuthFailIPKey is an address's failed-authentication counter.
func APIAuthFailIPKey(ip string) string { return "api:auth:ip:" + ip }
