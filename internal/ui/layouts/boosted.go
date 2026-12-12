package layouts

import "context"

type boostedPageKey struct{}

type historyRestoreKey struct{}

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

// WithHistoryRestore marks a boosted page answer as htmx re-fetching a page
// for the back button. htmx swaps that response straight into the history
// element and applies no out-of-band swaps, so the layout must leave them out.
func WithHistoryRestore(ctx context.Context) context.Context {
	return context.WithValue(ctx, historyRestoreKey{}, true)
}

// HistoryRestore reports whether WithHistoryRestore marked this request.
func HistoryRestore(ctx context.Context) bool {
	v, _ := ctx.Value(historyRestoreKey{}).(bool)
	return v
}
