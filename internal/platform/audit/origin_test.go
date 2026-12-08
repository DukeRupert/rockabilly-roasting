package audit

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestWithOrigin(t *testing.T) {
	t.Run("no origin leaves the entry alone", func(t *testing.T) {
		e := AuditEntry{Action: "x"}
		assert.Equal(t, e, withOrigin(context.Background(), e))
	})

	t.Run("fills what the entry left empty, and names the token", func(t *testing.T) {
		tok := uuid.New()
		ctx := WithOrigin(context.Background(), Origin{TokenID: &tok, RequestID: "req-1", IP: "203.0.113.9"})
		got := withOrigin(ctx, AuditEntry{Metadata: map[string]any{"k": "v"}})
		assert.Equal(t, "req-1", got.RequestID)
		if assert.NotNil(t, got.IPAddress) {
			assert.Equal(t, "203.0.113.9", *got.IPAddress)
		}
		via, _ := got.Metadata["via"].(string)
		assert.Equal(t, "token:"+tok.String(), via)
		assert.Equal(t, "v", got.Metadata["k"])
	})

	t.Run("the entry's own values win, and its map is not written to", func(t *testing.T) {
		ip := "198.51.100.1"
		meta := map[string]any{}
		tok := uuid.New()
		ctx := WithOrigin(context.Background(), Origin{TokenID: &tok, RequestID: "req-1", IP: "203.0.113.9"})
		got := withOrigin(ctx, AuditEntry{RequestID: "own", IPAddress: &ip, Metadata: meta})
		assert.Equal(t, "own", got.RequestID)
		assert.Equal(t, "198.51.100.1", *got.IPAddress)
		assert.Empty(t, meta, "the caller's metadata map is copied, not mutated")
	})

	t.Run("a session origin adds no via", func(t *testing.T) {
		ctx := WithOrigin(context.Background(), Origin{RequestID: "req-2"})
		got := withOrigin(ctx, AuditEntry{})
		assert.NotContains(t, got.Metadata, "via")
	})
}
