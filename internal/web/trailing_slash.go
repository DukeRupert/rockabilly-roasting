package web

import (
	"net/http"
	"path"
	"strings"
)

// notFoundPattern is the catch-all route that serves the branded 404.
const notFoundPattern = "GET /"

// redirectTrailingSlash sends a GET or HEAD for /page/ to /page with a 301
// when /page/ has no route of its own and /page does. Links and old
// WooCommerce URLs with a trailing slash otherwise land on the 404 page,
// and search engines count them as broken.
//
// It asks the mux rather than keeping a list, so a new page is covered the
// day it is added, and subtree routes such as /admin/ and /static/, which
// match their own slash paths, are never touched. The query string is kept.
func redirectTrailingSlash(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if target, ok := trailingSlashTarget(mux, r); ok {
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// trailingSlashTarget returns where a trailing-slash request should go, if
// anywhere.
func trailingSlashTarget(mux *http.ServeMux, r *http.Request) (string, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "", false
	}
	p := r.URL.Path
	if len(p) < 2 || !strings.HasSuffix(p, "/") {
		return "", false
	}
	// Only a clean path with one trailing slash. This also refuses
	// "//host/", which would otherwise become a protocol-relative
	// redirect to another site.
	trimmed := strings.TrimSuffix(p, "/")
	if path.Clean(p) != trimmed {
		return "", false
	}
	if _, pattern := mux.Handler(r); pattern != notFoundPattern {
		return "", false
	}

	clean := r.Clone(r.Context())
	clean.URL.Path = trimmed
	clean.URL.RawPath = ""
	if _, pattern := mux.Handler(clean); pattern == notFoundPattern || pattern == "" {
		return "", false
	}

	target := strings.TrimSuffix(r.URL.EscapedPath(), "/")
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	return target, true
}
