package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/store"
)

// The JSON API under /api/v1/, for programs: the shop's Claude Code agent,
// calling it with a staff API token (GET /api/v1/describe lists the routes). Ported from hiri-core. Every route is in
// api.Routes; web holds a handler for each by name (apiHandlers) and
// registers them by looping the table, each behind
//
//	requireAPIToken → the per-token limit → requireModule → requirePermission → handle
//
// and every answer, an error included, is JSON. A token reaches nothing under
// /admin: requireStaffSession reads only the session cookie.

// apiMethods are the methods the main mux sends to the API. Listed because a
// methodless "/api/v1/" would conflict with the storefront's "GET /".
var apiMethods = []string{
	http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions,
}

// registerAPIRoutes mounts the API on the main mux.
func (d *Deps) registerAPIRoutes(mux routeMux) {
	h := d.apiHandler(api.Routes, d.apiHandlers())
	for _, method := range apiMethods {
		mux.Handle(method+" "+api.Prefix, h)
	}
}

// markAPIRequests marks a request to the API on its context
// (domain.WithAPIRequest). It is the one place that reads the path for this:
// it sits outside the rate limiter, the cross-origin check and the error
// pages, so each of them answers an API request in JSON.
func markAPIRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, api.Prefix) {
			r = r.WithContext(domain.WithAPIRequest(r.Context()))
		}
		next.ServeHTTP(w, r)
	})
}

// apiHandler is routes, each with its handler from handlers, behind the gate.
// A route with no handler is a wiring mistake and panics at startup
// (TestAPIRoutes_TableAndHandlersAgree catches it first).
func (d *Deps) apiHandler(routes []api.Route, handlers map[string]http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	methods := map[string][]string{}
	var paths []string
	for _, rt := range routes {
		h, ok := handlers[rt.Name]
		if !ok {
			panic("api route " + rt.Name + " has no handler")
		}
		handler := withAPIParams(rt, h)
		if rt.Perm != "" {
			handler = d.requirePermission(rt.Perm, handler)
		}
		// A read-only owner writes nothing here either. A viewer can't be
		// given a token, but one minted before a demotion to viewer outlives
		// it, and orders.note needs only orders:view, which a viewer holds.
		if rt.Write || rt.Method != http.MethodGet {
			handler = refuseReadOnly(handler)
		}
		// Outside the permission, as everywhere: a module that is off is
		// a route that does not exist, for every token alike.
		if rt.Module != "" {
			handler = d.requireAPIModule(domain.Module(rt.Module), handler)
		}
		mux.Handle(rt.Pattern(), handler)
		if _, seen := methods[rt.Path]; !seen {
			paths = append(paths, rt.Path)
		}
		methods[rt.Path] = append(methods[rt.Path], rt.Method)
	}
	// A route's path asked with another method is a 405 naming the ones it
	// takes; a path no route has is a 404. Registered once per method the
	// path does not take, not methodless, so a methodless pattern never
	// outranks a more specific one of another route.
	for _, path := range paths {
		allow := strings.Join(methods[path], ", ")
		notAllowed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			Error(w, r, errAPIMethodNotAllowed)
		})
		for _, m := range apiMethods {
			if !slices.Contains(methods[path], m) {
				mux.Handle(m+" "+path, notAllowed)
			}
		}
	}
	mux.HandleFunc(api.Prefix, func(w http.ResponseWriter, r *http.Request) {
		Error(w, r, errAPINotFound)
	})
	return d.requireAPIToken(mux)
}

// requireAPIModule is requireModule answering in JSON: with the module off,
// the route is not found.
func (d *Deps) requireAPIModule(m domain.Module, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.ModuleService.Enabled(m) {
			Error(w, r, errAPINotFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAPIToken is the API's gate. It authenticates the request's bearer
// token, then puts its owner on the context as a staff session would
// (auth.WithStaff), with the token beside it (auth.WithAPIToken), so
// requirePermission also checks the token's scopes, and the request's origin
// for the audit log. The owner is read fresh on every request
// (APITokenService.Authenticate), so a demotion or deactivation takes effect
// at once.
//
// Every failure is one JSON 401 with a Bearer challenge, never a redirect to
// the sign-in page; why it failed goes to the request's log line. Failed
// attempts are limited per address, and a token's requests per token.
func (d *Deps) requireAPIToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		denyCaching(w)
		ctx := r.Context()
		ip := ratelimit.ClientIP(r)

		// Every attempt counts against the address and a success is
		// released, so what stays counted is failures.
		failKey := ratelimit.APIAuthFailIPKey(ip)
		if allowed, _, resetAt, err := d.RateLimiter.Allow(ctx, failKey, ratelimit.APIAuthFailIPLimit, ratelimit.APIAuthFailWindow); err == nil && !allowed {
			ratelimit.Refuse(w, r, resetAt)
			return
		}

		var tok *domain.APIToken
		var staff *domain.Staff
		err := fmt.Errorf("%w: no bearer token", app.ErrAPITokenInvalid)
		if raw, ok := bearerToken(r); ok {
			err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
				var txErr error
				tok, staff, txErr = d.APITokenService.Authenticate(ctx, tx, raw, ip)
				return txErr
			})
		}
		if err != nil {
			if errors.Is(err, app.ErrAPITokenInvalid) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="hiri"`)
			}
			Error(w, r, err)
			return
		}
		_ = d.RateLimiter.Reset(ctx, failKey) //nolint:errcheck // a failed reset only leaves the count standing

		if allowed, _, resetAt, err := d.RateLimiter.Allow(ctx, ratelimit.APITokenKey(tok.ID.String()), ratelimit.APITokenLimit, ratelimit.APITokenWindow); err == nil && !allowed {
			ratelimit.Refuse(w, r, resetAt)
			return
		}

		requestID, _ := logging.RequestID(ctx)
		ctx = auth.WithStaff(ctx, staff)
		ctx = auth.WithAPIToken(ctx, auth.APIToken{ID: tok.ID, Name: tok.Name, Scopes: tok.Scopes, ExpiresAt: tok.ExpiresAt})
		ctx = audit.WithOrigin(ctx, audit.Origin{TokenID: &tok.ID, RequestID: requestID, IP: ip})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// bearerToken is the token an Authorization: Bearer header carries. The
// header is the only place one is read: never a query parameter, never a
// path segment.
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}
