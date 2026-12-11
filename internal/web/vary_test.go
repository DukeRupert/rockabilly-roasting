package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// SEO step 43: a page that answers htmx with a partial must say so in Vary,
// or a cache can serve the partial to a direct load.
func TestVaryHXRequest(t *testing.T) {
	h := varyHXRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
	}))

	for _, path := range []string{"/", "/catalog/chop-top", "/admin/orders"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, []string{"HX-Request", "Accept-Encoding"}, rec.Header().Values("Vary"), path)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/rockabilly-logo.png", nil))
	assert.Equal(t, []string{"Accept-Encoding"}, rec.Header().Values("Vary"), "static files don't branch on HX-Request")
}
