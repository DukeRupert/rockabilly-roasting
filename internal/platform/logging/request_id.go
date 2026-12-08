package logging

import "context"

type requestIDKey struct{}

// WithRequestID stores the request's ID in ctx. The request-ID middleware
// calls it once per request, so code below it can name the request (an API
// error body, an audit row) without parsing the logger.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID is the ID WithRequestID stored, if any.
func RequestID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(requestIDKey{}).(string)
	return id, ok
}
