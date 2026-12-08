package api

import (
	"net/http"
	"time"
)

var auditRoutes = []Route{
	{
		Name: "audit.list", Method: http.MethodGet, Path: "/api/v1/audit",
		Summary: "The audit log, newest first.", Perm: "audit:view",
		Params: listParams(
			Param{Name: "action", In: "query", Type: "string", Help: "one action, e.g. order.shipped"},
			Param{Name: "resource_type", In: "query", Type: "string", Help: "e.g. order"},
			Param{Name: "resource_id", In: "query", Type: "string"},
			Param{Name: "actor_id", In: "query", Type: "string", Help: "a staff member's id"},
			Param{Name: "from", In: "query", Type: "string", Help: "RFC 3339; entries at or after"},
			Param{Name: "to", In: "query", Type: "string", Help: "RFC 3339; entries at or before"},
		),
	},
}

// AuditEntry is one entry in the audit log. It has no after_snapshot: a
// snapshot is the whole record as it was written, and some (a shipment's,
// with its label's URL) hold what works as a credential. Metadata has any
// field named like a secret replaced.
type AuditEntry struct {
	ID           string         `json:"id"`
	ActorType    string         `json:"actor_type"`
	ActorID      *string        `json:"actor_id"`
	ActorName    string         `json:"actor_name"`
	Action       string         `json:"action"`
	ResourceType string         `json:"resource_type"`
	ResourceID   string         `json:"resource_id"`
	Reason       *string        `json:"reason"`
	Metadata     map[string]any `json:"metadata"`
	RequestID    string         `json:"request_id"`
	IPAddress    *string        `json:"ip_address"`
	CreatedAt    time.Time      `json:"created_at"`
}
