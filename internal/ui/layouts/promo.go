package layouts

import (
	"context"
	"strings"

	"github.com/dukerupert/hiri/internal/domain"
)

type promoBannersKey struct{}

// WithPromoBanners attaches the source of the storefront's offer strip to a
// request. The source is called only when a page renders the storefront
// layout, so API calls and assets never pay for the lookup.
func WithPromoBanners(ctx context.Context, src func() []domain.PromoBanner) context.Context {
	return context.WithValue(ctx, promoBannersKey{}, src)
}

// promoBanners is the offer strip for this request, or nothing when no source
// was attached.
func promoBanners(ctx context.Context) []domain.PromoBanner {
	src, ok := ctx.Value(promoBannersKey{}).(func() []domain.PromoBanner)
	if !ok || src == nil {
		return nil
	}
	return src()
}

// promoHasAsterisk reports whether any banner line carries an asterisk, the
// mark that sends shoppers to the offer limits on the terms page.
func promoHasAsterisk(banners []domain.PromoBanner) bool {
	for _, b := range banners {
		if strings.Contains(b.Text, "*") {
			return true
		}
	}
	return false
}

// Preload is one <link rel="preload" as="image">, scoped by media so each
// breakpoint fetches only its own file.
type Preload struct {
	Href  string
	Type  string // e.g. "image/webp"; browsers skip types they can't use
	Media string // e.g. "(max-width: 767px)"
}
