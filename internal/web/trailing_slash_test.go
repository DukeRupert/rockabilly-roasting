package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// slashTestMux mirrors the router's shapes: exact pages, a {slug} page, a
// subtree route, the home page and the catch-all 404.
func slashTestMux() *http.ServeMux {
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", ok)
	mux.HandleFunc("GET /subscriptions", ok)
	mux.HandleFunc("GET /catalog/{slug}", ok)
	mux.HandleFunc("POST /cart/add", ok)
	mux.HandleFunc("GET /static/", ok)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	return mux
}

func TestTrailingSlashRedirects(t *testing.T) {
	mux := slashTestMux()
	h := redirectTrailingSlash(mux, mux)

	cases := []struct {
		method, target string
		wantCode       int // checked only for redirects
		wantLocation   string
	}{
		{"GET", "/subscriptions/", http.StatusMovedPermanently, "/subscriptions"},
		{"GET", "/catalog/chop-top/", http.StatusMovedPermanently, "/catalog/chop-top"},
		{"HEAD", "/catalog/chop-top/", http.StatusMovedPermanently, "/catalog/chop-top"},
		{"GET", "/subscriptions/?code=WELCOME50&utm_source=x", http.StatusMovedPermanently, "/subscriptions?code=WELCOME50&utm_source=x"},
		{"GET", "/catalog/caf%C3%A9/", http.StatusMovedPermanently, "/catalog/caf%C3%A9"},

		// Left alone.
		{"GET", "/", http.StatusOK, ""},                      // home
		{"GET", "/subscriptions", http.StatusOK, ""},         // already clean
		{"GET", "/static/", http.StatusOK, ""},               // subtree route owns its slash
		{"GET", "/no-such-page/", http.StatusNotFound, ""},   // nothing to redirect to
		{"POST", "/subscriptions/", http.StatusNotFound, ""}, // left alone; the mux answers 405
		{"GET", "/subscriptions//", http.StatusNotFound, ""}, // not one clean trailing slash
		{"GET", "//subscriptions/", http.StatusNotFound, ""}, // would be a protocol-relative redirect to host "subscriptions"
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.target, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.target, nil)
			if c.wantLocation == "" {
				// ServeMux may still clean an unclean path itself (always
				// on the same host); this only checks we add no redirect.
				target, ok := trailingSlashTarget(mux, req)
				assert.False(t, ok, "redirected to %q", target)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, c.wantCode, rec.Code)
			assert.Equal(t, c.wantLocation, rec.Header().Get("Location"))
		})
	}
}

// The redirect recognises a 404 by the catch-all's pattern string, as
// ServeMux reports it. If a Go release changes how that string is spelled,
// every trailing-slash URL would quietly go back to 404; this fails first.
func TestNotFoundPatternAsReported(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /subscriptions", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	_, pattern := mux.Handler(httptest.NewRequest("GET", "/nowhere", nil))
	assert.Equal(t, notFoundPattern, pattern, "the catch-all pattern string the redirect relies on has changed")
}
