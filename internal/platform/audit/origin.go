package audit

import (
	"context"

	"github.com/google/uuid"
)

// Origin is where the request a write came from: its request id, the
// client's address, and the API token it was made with, if any. The staff
// session and the API's gate put it on the context, so every service's Record
// call fills audit_log.request_id and ip_address without its signature
// changing. Here rather than in platform/logging, which this package may not
// import.
type Origin struct {
	TokenID   *uuid.UUID
	RequestID string
	IP        string
}

type originKey struct{}

// WithOrigin stores the request's origin in ctx.
func WithOrigin(ctx context.Context, o Origin) context.Context {
	return context.WithValue(ctx, originKey{}, o)
}

// OriginFrom returns the request's origin, if one was stored.
func OriginFrom(ctx context.Context) (Origin, bool) {
	o, ok := ctx.Value(originKey{}).(Origin)
	return o, ok
}

// withOrigin fills what entry leaves empty from ctx's origin, and says which
// token made it. An entry's own values win.
func withOrigin(ctx context.Context, entry AuditEntry) AuditEntry {
	o, ok := OriginFrom(ctx)
	if !ok {
		return entry
	}
	if entry.RequestID == "" {
		entry.RequestID = o.RequestID
	}
	if entry.IPAddress == nil && o.IP != "" {
		ip := o.IP
		entry.IPAddress = &ip
	}
	if o.TokenID != nil {
		meta := make(map[string]any, len(entry.Metadata)+1)
		for k, v := range entry.Metadata {
			meta[k] = v
		}
		meta["via"] = "token:" + o.TokenID.String()
		entry.Metadata = meta
	}
	return entry
}
