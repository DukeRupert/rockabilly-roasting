package web

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/redact"
	"github.com/dukerupert/hiri/internal/store"
)

// handleAPIJobsDead is GET /api/v1/jobs/dead: background jobs that ran out
// of retries, newest failure first, their arguments redacted and every URL
// in their last error cut to its host. Read only:
// retrying or dismissing one stays in the admin.
func (d *Deps) handleAPIJobsDead(w http.ResponseWriter, r *http.Request) {
	limit, offset := apiPage(r)
	kind := queryString(r, "kind")
	ctx := r.Context()
	var jobs []domain.DeadJob
	var total int
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		if jobs, txErr = d.JobHealthService.ListDeadJobs(ctx, tx, kind, limit, offset); txErr != nil {
			return txErr
		}
		if kind == "" {
			total, txErr = d.JobHealthService.CountDeadJobs(ctx, tx)
			return txErr
		}
		kinds, txErr := d.JobHealthService.CountDeadJobsByKind(ctx, tx)
		for _, k := range kinds {
			if k.Kind == kind {
				total = k.Count
			}
		}
		return txErr
	}); err != nil {
		Error(w, r, err)
		return
	}
	items := make([]api.DeadJob, 0, len(jobs))
	for _, j := range jobs {
		items = append(items, api.DeadJob{
			ID: j.ID, Kind: j.Kind, Queue: j.Queue, Attempt: j.Attempt, MaxAttempts: j.MaxAttempts,
			LastError: redact.Text(j.LastError), Args: redact.JSON([]byte(j.Args)),
			CreatedAt: utc(j.CreatedAt), FinalizedAt: utc(j.FinalizedAt),
		})
	}
	JSON(w, http.StatusOK, api.List[api.DeadJob]{Items: items, Total: total, Limit: limit, Offset: offset})
}
