package layouts

import "context"

type boostedPageKey struct{}

// WithBoostedPage marks a request as an hx-boost navigation into
// #main-content: the Storefront layout then renders only the page's <title>
// and content, not the whole document. Set by the web package's
// boostedPages middleware.
func WithBoostedPage(ctx context.Context) context.Context {
	return context.WithValue(ctx, boostedPageKey{}, true)
}

// BoostedPage reports whether WithBoostedPage marked this request.
func BoostedPage(ctx context.Context) bool {
	v, _ := ctx.Value(boostedPageKey{}).(bool)
	return v
}
