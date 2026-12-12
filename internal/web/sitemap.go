package web

import (
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/help"
	"github.com/dukerupert/hiri/internal/store"
)

// pageLastMod is the date each sitemap page's own content last changed,
// as YYYY-MM-DD. Search engines trust lastmod only while it is honest, so
// a date here must move only when the words on that page move: bump it in
// the same commit as a copy change to the page's template or help article,
// and leave it alone for refactors that change nothing a reader sees.
//
// Seeded on 2026-12-01 from the last commit to each page's source, then
// moved to 2026-12-04 with #91, which rewrote each page's <title> and many
// descriptions. Later copy changes moved single pages on from there (#98:
// /privacy and /help/checkout, for the checkout email box; 2026-12-11:
// "roasted to order", the ship-time line, and the help guides' numbers;
// /privacy for what Google Ads gets on a purchase and the link cookie).
//
// TestSitemapEveryPageHasLastMod fails if a sitemap page has no entry.
var pageLastMod = map[string]string{
	"/":              "2026-12-11", // home.templ
	"/catalog":       "2026-12-11", // catalog.templ
	"/subscriptions": "2026-12-11", // subscriptions.templ
	"/quiz":          "2026-12-04", // quiz.templ
	"/wholesale":     "2026-12-04", // wholesale.templ
	"/about":         "2026-12-11", // about.templ
	"/help":          "2026-12-04", // help.templ
	"/shipping":      "2026-12-11", // shipping.templ
	"/privacy":       "2026-12-11", // privacy.templ
	"/terms":         "2026-12-11", // terms.templ

	"/help/shopping":      "2026-12-11", // docs/guide/storefront/shopping.md
	"/help/checkout":      "2026-12-06", // docs/guide/storefront/checkout.md
	"/help/subscriptions": "2026-12-11", // docs/guide/storefront/subscriptions.md
	"/help/account":       "2026-12-04", // docs/guide/storefront/account.md
}

// productPageLastMod is the date product.templ's shared copy last changed.
// A product page's lastmod is the later of this and the product's own
// UpdatedAt, since either one changes what the page says.
const productPageLastMod = "2026-12-11" // the trust line, the stamp and "Save 10%"

// sitemapStaticPaths lists the static pages in the sitemap, in order.
// Cart, checkout, account and code URLs are deliberately absent.
var sitemapStaticPaths = []string{
	"/", "/catalog", "/subscriptions", "/quiz", "/wholesale",
	"/about", "/help", "/shipping", "/privacy", "/terms",
}

// productListingPaths are the pages that show product cards, so a product
// edit changes them too: their lastmod is the later of their own date and
// the newest product's. /quiz renders the subscribable product cards.
var productListingPaths = map[string]bool{"/": true, "/catalog": true, "/subscriptions": true, "/quiz": true}

type sitemapEntry struct {
	Path    string
	LastMod string // YYYY-MM-DD; empty means the page has no known date
}

// sitemapEntries builds the sitemap's pages: the static pages, the given
// help articles and the given active products. It is separate from the
// handler so the rules can be tested without a database.
func sitemapEntries(articles []help.Article, products []domain.Product) []sitemapEntry {
	newestProduct := ""
	for _, p := range products {
		newestProduct = laterDate(newestProduct, p.UpdatedAt.UTC().Format(time.DateOnly))
	}

	entries := make([]sitemapEntry, 0, len(sitemapStaticPaths)+len(articles)+len(products))
	for _, path := range sitemapStaticPaths {
		lm := pageLastMod[path]
		if productListingPaths[path] {
			lm = laterDate(lm, newestProduct)
		}
		entries = append(entries, sitemapEntry{Path: path, LastMod: lm})
	}
	for _, art := range articles {
		path := "/help/" + art.Slug
		entries = append(entries, sitemapEntry{Path: path, LastMod: pageLastMod[path]})
	}
	for _, p := range products {
		entries = append(entries, sitemapEntry{
			Path:    "/catalog/" + p.Slug,
			LastMod: laterDate(productPageLastMod, p.UpdatedAt.UTC().Format(time.DateOnly)),
		})
	}
	return entries
}

// laterDate returns the later of two YYYY-MM-DD dates; an empty one loses.
// The fixed-width format makes string comparison a date comparison.
func laterDate(a, b string) string {
	if b > a {
		return b
	}
	return a
}

// sitemapXML renders the entries as a sitemap. Only loc and lastmod are
// written: Google ignores priority and changefreq.
func sitemapXML(base string, entries []sitemapEntry) string {
	base = strings.TrimRight(base, "/")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString(`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	for _, e := range entries {
		b.WriteString(`<url><loc>` + html.EscapeString(base+e.Path) + `</loc>`)
		if e.LastMod != "" {
			b.WriteString(`<lastmod>` + e.LastMod + `</lastmod>`)
		}
		b.WriteString(`</url>`)
	}
	b.WriteString(`</urlset>`)
	return b.String()
}

// handleSitemapXML serves the sitemap: static pages, storefront help
// articles and active retail product pages.
func (d *Deps) handleSitemapXML(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	activeStatus := domain.ProductStatusActive
	filter := store.ProductFilter{
		Status:     &activeStatus,
		Limit:      500,
		Visibility: d.retailVisibility(),
	}
	var products []domain.Product
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		products, txErr = d.CatalogService.ListProducts(ctx, tx, filter)
		return txErr
	})
	if err != nil {
		d.Logger.Error("sitemap: failed to list products", "error", err)
		// Continue with static pages only
	}

	entries := sitemapEntries(d.HelpRegistry.TOC("storefront"), products)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Write([]byte(sitemapXML(d.BaseURL, entries))) //nolint:errcheck
}
