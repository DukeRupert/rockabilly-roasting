package web

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/redact"
	"github.com/dukerupert/hiri/internal/store"
)

// handleAPIAuditList is GET /api/v1/audit. An entry's after_snapshot is left
// out: it is the whole record as it was written, and a shipment's holds its
// label's URL, which works as a credential. Metadata is redacted.
func (d *Deps) handleAPIAuditList(w http.ResponseWriter, r *http.Request) {
	limit, offset := apiPage(r)
	f := store.AuditFilter{Limit: limit, Offset: offset}
	if v := queryString(r, "action"); v != "" {
		f.Action = &v
	}
	if v := queryString(r, "resource_type"); v != "" {
		f.ResourceType = &v
	}
	var err error
	if f.ResourceID, err = queryUUID(r, "resource_id"); err == nil {
		if f.ActorID, err = queryUUID(r, "actor_id"); err == nil {
			if f.From, err = queryTime(r, "from"); err == nil {
				f.To, err = queryTime(r, "to")
			}
		}
	}
	if err != nil {
		Error(w, r, err)
		return
	}

	ctx := r.Context()
	var entries []domain.AuditEntry
	var total int
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		if entries, txErr = d.AuditQueryService.List(ctx, tx, f); txErr != nil {
			return txErr
		}
		total, txErr = d.AuditQueryService.Count(ctx, tx, f)
		return txErr
	}); err != nil {
		Error(w, r, err)
		return
	}
	items := make([]api.AuditEntry, 0, len(entries))
	for _, e := range entries {
		items = append(items, api.AuditEntry{
			ID: e.ID.String(), ActorType: string(e.ActorType), ActorID: idString(e.ActorID), ActorName: e.ActorName,
			Action: e.Action, ResourceType: e.ResourceType, ResourceID: e.ResourceID.String(), Reason: e.Reason,
			Metadata: redact.Map(e.Metadata), RequestID: e.RequestID, IPAddress: e.IPAddress, CreatedAt: utc(e.CreatedAt),
		})
	}
	JSON(w, http.StatusOK, api.List[api.AuditEntry]{Items: items, Total: total, Limit: limit, Offset: offset})
}
