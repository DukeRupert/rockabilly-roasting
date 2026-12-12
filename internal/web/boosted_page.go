package web

import (
	"net/http"
	"strings"

	"github.com/dukerupert/hiri/internal/ui/layouts"
)

// boostedPages answers an hx-boost navigation with the page's own <title>.
//
// The storefront body boosts every link into #main-content, and a handler
// answers an htmx request with its content partial, which has no <title>: so
// after the first page the browser tab, and every GA4 page_view, kept naming
// the page the visit started on. Rather than teach some ninety handler
// branches the title, a boosted page load is treated as an ordinary page load
// (IsHTMX is false for it), and the Storefront layout, seeing the mark this
// sets, renders just the <title> and the content instead of the whole
// document. htmx takes that <title> as the document's title.
//
// Only a boosted GET aimed at #main-content, or a history restore (see
// isBoostedPageLoad): a filter swap into another target, a poller
// re-rendering #main-content without boost and a form post all keep the
// partial they get today. The admin has its own
// layout, and the driver's route page is its own document, so neither is
// marked.
//
// A redirect from a marked request becomes HX-Redirect. A handler that saw
// IsHTMX would have sent HX-Redirect itself (a full navigation); answering
// with a plain 302 instead would have htmx follow it in the background and
// swap the destination into #main-content under the old address.
func boostedPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isBoostedPageLoad(r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx := layouts.WithBoostedPage(r.Context())
		if isHistoryRestore(r) {
			// htmx's restore loader ignores HX-Redirect (it would paste the
			// redirect's body into the page), but the browser follows a
			// plain redirect for it. So no rewrite, and no out-of-band parts.
			next.ServeHTTP(w, r.WithContext(layouts.WithHistoryRestore(ctx)))
			return
		}
		next.ServeHTTP(&boostedRedirectWriter{ResponseWriter: w}, r.WithContext(ctx))
	})
}

func isBoostedPageLoad(r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get("HX-Request") != "true" {
		return false
	}
	// A history restore is htmx re-fetching a page the back button needs and
	// its cache has lost. It swaps the answer into #main-content (the
	// hx-history-elt) and takes the title from it, so it wants exactly what a
	// boosted navigation gets. Before, it got the content partial swapped into
	// <body>, and the header and footer vanished. (Unlike a navigation, it
	// applies no out-of-band swaps and ignores HX-Redirect; see boostedPages.)
	restore := isHistoryRestore(r)
	boosted := r.Header.Get("HX-Boosted") == "true" && r.Header.Get("HX-Target") == "main-content"
	if !restore && !boosted {
		return false
	}
	for _, prefix := range []string{"/admin", "/api/", "/webhooks/", "/static/", "/routes/"} {
		if strings.HasPrefix(r.URL.Path, prefix) {
			return false
		}
	}
	return true
}

func isHistoryRestore(r *http.Request) bool {
	return r.Header.Get("HX-History-Restore-Request") == "true"
}

// boostedRedirectWriter turns a redirect into HX-Redirect; see boostedPages.
type boostedRedirectWriter struct {
	http.ResponseWriter
}

func (w *boostedRedirectWriter) WriteHeader(status int) {
	if status >= 300 && status < 400 {
		if loc := w.Header().Get("Location"); loc != "" {
			w.Header().Del("Location")
			w.Header().Set("HX-Redirect", loc)
			status = http.StatusOK
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *boostedRedirectWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
