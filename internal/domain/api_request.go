package domain

import "context"

// The request is one to the JSON API (under /api/v1/). Set once, by the
// outermost middleware that knows the path, so nothing else branches on the
// path: every layer that answers a request (web.Error, the rate limiter's
// refusal) reads this instead and answers in JSON. Here rather than in web
// because platform/ratelimit, which may import only domain, reads it too.

type apiRequestKey struct{}

// WithAPIRequest marks ctx as a request to the JSON API.
func WithAPIRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, apiRequestKey{}, true)
}

// IsAPIRequest reports whether ctx is a request to the JSON API.
func IsAPIRequest(ctx context.Context) bool {
	is, _ := ctx.Value(apiRequestKey{}).(bool)
	return is
}
