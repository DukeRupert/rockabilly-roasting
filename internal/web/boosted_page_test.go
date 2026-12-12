package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func boostedGet(target string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")
	r.Header.Set("HX-Target", "main-content")
	return r
}

func TestIsBoostedPageLoad(t *testing.T) {
	assert.True(t, isBoostedPageLoad(boostedGet("/catalog")))

	// htmx re-fetching a page the back button needs: no HX-Boosted, no
	// HX-Target, and it wants the title and the content all the same.
	restore := httptest.NewRequest(http.MethodGet, "/catalog/chop-top", nil)
	restore.Header.Set("HX-Request", "true")
	restore.Header.Set("HX-History-Restore-Request", "true")
	assert.True(t, isBoostedPageLoad(restore), "history restore")

	for name, r := range map[string]*http.Request{
		"plain page load": httptest.NewRequest(http.MethodGet, "/catalog", nil),
		"a POST (a boosted form)": func() *http.Request {
			r := boostedGet("/cart/add")
			r.Method = http.MethodPost
			return r
		}(),
		"another target (catalog filters)": func() *http.Request {
			r := boostedGet("/catalog")
			r.Header.Set("HX-Target", "catalog-results")
			return r
		}(),
		"not boosted (the order page's poller)": func() *http.Request {
			r := boostedGet("/account/orders/1")
			r.Header.Del("HX-Boosted")
			return r
		}(),
		"HX-Boosted without htmx": func() *http.Request {
			r := boostedGet("/catalog")
			r.Header.Del("HX-Request")
			return r
		}(),
		"api":          boostedGet("/api/checkout/cart"),
		"webhooks":     boostedGet("/webhooks/stripe"),
		"static":       boostedGet("/static/css/output.css"),
		"admin":        boostedGet("/admin/orders"),
		"driver route": boostedGet("/routes/abc"),
	} {
		assert.False(t, isBoostedPageLoad(r), name)
	}
}

func TestBoostedPages_PageGetsItsTitle(t *testing.T) {
	d := &Deps{BaseURL: "https://shop.test"}
	h := boostedPages(http.HandlerFunc(d.handleTermsPage))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, boostedGet("/terms"))
	body := w.Body.String()
	assert.True(t, strings.HasPrefix(strings.TrimSpace(body), "<title>Terms of Service | Rockabilly Roasting Co.</title>"),
		"htmx takes a top-level <title> as the new document title; got %.120q", body)
	assert.NotContains(t, strings.ToLower(body), "<!doctype", "only the title and the content, not the whole document")
	assert.NotContains(t, body, `id="main-content"`, "the content goes into #main-content, not a second one")
	assert.Contains(t, body, "Terms of Service")

	// An htmx request that isn't a boosted page load keeps the old partial.
	w = httptest.NewRecorder()
	r := boostedGet("/terms")
	r.Header.Del("HX-Boosted")
	h.ServeHTTP(w, r)
	assert.NotContains(t, w.Body.String(), "<title>")
	assert.NotContains(t, strings.ToLower(w.Body.String()), "<!doctype")

	// A direct load is the whole document.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/terms", nil))
	assert.Contains(t, strings.ToLower(w.Body.String()), "<!doctype html>")
}

func TestBoostedPages_RedirectBecomesHXRedirect(t *testing.T) {
	h := boostedPages(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.False(t, IsHTMX(r), "a boosted page load is answered as a page")
		http.Redirect(w, r, "/account/login?next=%2Faccount", http.StatusSeeOther)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, boostedGet("/account"))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "/account/login?next=%2Faccount", w.Header().Get("HX-Redirect"), "a full navigation, as before")
	assert.Empty(t, w.Header().Get("Location"), "or htmx follows it in the background")
}

func TestBoostedPages_ErrorsStillToast(t *testing.T) {
	h := boostedPages(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Error(w, r, assert.AnError)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, boostedGet("/catalog"))
	assert.Equal(t, "none", w.Header().Get("HX-Reswap"))
	assert.NotContains(t, w.Header().Get("Content-Type"), "json")
}

func TestBoostedPages_CartKeepsTheHeaderBadgeInSync(t *testing.T) {
	d := &Deps{BaseURL: "https://shop.test"}
	h := boostedPages(http.HandlerFunc(d.handleCartView))

	// No cart cookie: an empty cart, so the badge says so even if the header
	// still shows a count from another tab.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, boostedGet("/cart"))
	body := w.Body.String()
	assert.Contains(t, body, "<title>Cart | Rockabilly Roasting Co.</title>")
	assert.Contains(t, body, `id="cart-badge"`)
	assert.Contains(t, body, `hx-swap-oob="true"`, "the badge lives in the header, outside the swap")

	// Pages that don't load the cart send no badge: their CartCount may be 0.
	w = httptest.NewRecorder()
	boostedPages(http.HandlerFunc(d.handleTermsPage)).ServeHTTP(w, boostedGet("/terms"))
	assert.NotContains(t, w.Body.String(), `id="cart-badge"`)
}

func TestBoostedPages_HistoryRestoreGetsTitleAndContent(t *testing.T) {
	d := &Deps{BaseURL: "https://shop.test"}
	r := httptest.NewRequest(http.MethodGet, "/terms", nil)
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-History-Restore-Request", "true")
	w := httptest.NewRecorder()
	boostedPages(http.HandlerFunc(d.handleTermsPage)).ServeHTTP(w, r)
	body := w.Body.String()
	assert.True(t, strings.HasPrefix(strings.TrimSpace(body), "<title>Terms of Service | Rockabilly Roasting Co.</title>"))
	assert.NotContains(t, strings.ToLower(body), "<!doctype")
}

// The router applies boostedPages: a boosted visit to a real route gets its
// <title>.
func TestRouter_BoostedNavigationGetsTheTitle(t *testing.T) {
	d := newAPITestDeps()
	w := httptest.NewRecorder()
	NewRouter(d).ServeHTTP(w, boostedGet("/terms"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, strings.HasPrefix(strings.TrimSpace(w.Body.String()), "<title>Terms of Service"),
		"got %.120q", w.Body.String())
}

func restoreGet(target string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-History-Restore-Request", "true")
	return r
}

// htmx's restore loader pastes the answer into #main-content whole: it applies
// no out-of-band swaps and ignores HX-Redirect.
func TestBoostedPages_HistoryRestoreHasNoOutOfBandPartsAndRealRedirects(t *testing.T) {
	d := &Deps{BaseURL: "https://shop.test"}

	w := httptest.NewRecorder()
	boostedPages(http.HandlerFunc(d.handleCartView)).ServeHTTP(w, restoreGet("/cart"))
	assert.Contains(t, w.Body.String(), "<title>Cart | Rockabilly Roasting Co.</title>")
	assert.NotContains(t, w.Body.String(), `id="cart-badge"`, "it would show up in the page as a stray badge")

	w = httptest.NewRecorder()
	boostedPages(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/wholesale/login", http.StatusSeeOther)
	})).ServeHTTP(w, restoreGet("/wholesale/checkout"))
	assert.Equal(t, http.StatusSeeOther, w.Code, "the browser follows a real redirect for the restore loader")
	assert.Equal(t, "/wholesale/login", w.Header().Get("Location"))
	assert.Empty(t, w.Header().Get("HX-Redirect"))
}
