package web

import (
	"net/http"
	"strings"
)

// varyHXRequest adds "Vary: HX-Request" to every page response. Handlers
// answer an htmx request (HX-Request: true) with a partial and any other
// request with the full page, at the same URL. Without Vary, a cache between
// us and the visitor (the browser's own, or Cloudflare's) may store the partial
// and hand it to a direct load, or to a crawler, which then sees a page with
// no <head> (SEO step 43).
//
// It is set here rather than in each handler that branches on IsHTMX, so a
// handler added tomorrow is covered without remembering to. Static files
// never branch on the header, so they are left alone.
//
// Add, not Set: a handler that names another Vary header keeps it.
func varyHXRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			w.Header().Add("Vary", "HX-Request")
		}
		next.ServeHTTP(w, r)
	})
}
