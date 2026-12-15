package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/store"
)

// followOnRetryAfter is how long a move waits on a subscription whose charge
// is in flight or due. Renewals run at the anchor hour and settle in minutes.
const followOnRetryAfter = 30 * time.Minute

// SeasonalFollowOnArgs moves an archived product's subscribers onto its
// follow-on coffee. Enqueued in the transaction that archives the product.
type SeasonalFollowOnArgs struct {
	ProductID uuid.UUID `json:"product_id"`
}

// Kind returns the job kind identifier.
func (SeasonalFollowOnArgs) Kind() string { return "seasonal_follow_on" }

// InsertOpts keeps one move per product queued or running at a time, so
// archiving twice in a row queues the work once. Finished jobs are left out of
// the uniqueness check: a product put back on sale and archived again a season
// later must move its new subscribers.
func (SeasonalFollowOnArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{
		ByArgs: true,
		ByState: []rivertype.JobState{
			rivertype.JobStateAvailable,
			rivertype.JobStatePending,
			rivertype.JobStateRunning,
			rivertype.JobStateRetryable,
			rivertype.JobStateScheduled,
		},
	}}
}

// SeasonalFollowOnWorker moves each subscriber in its own transaction, with
// that subscriber's email enqueued in the same one, so a failure partway
// leaves everyone either moved and told or untouched. Running again is safe:
// a moved subscription is no longer on the product.
type SeasonalFollowOnWorker struct {
	river.WorkerDefaults[SeasonalFollowOnArgs]
	subs   *app.SubscriptionService
	pool   *pgxpool.Pool
	client *river.Client[pgx.Tx]
}

// NewSeasonalFollowOnWorker creates a new worker.
func NewSeasonalFollowOnWorker(subs *app.SubscriptionService, pool *pgxpool.Pool, client *river.Client[pgx.Tx]) *SeasonalFollowOnWorker {
	return &SeasonalFollowOnWorker{subs: subs, pool: pool, client: client}
}

// Work moves every subscriber it can. Any it could not move fail the job, so
// River retries it; otherwise it snoozes for the ones whose charge may be in
// flight.
func (w *SeasonalFollowOnWorker) Work(ctx context.Context, job *river.Job[SeasonalFollowOnArgs]) error {
	var ids []uuid.UUID
	if err := store.Tx(ctx, w.pool, func(tx pgx.Tx) error {
		var err error
		ids, err = w.subs.FollowOnSubscriptions(ctx, tx, job.Args.ProductID)
		return err
	}); err != nil {
		return fmt.Errorf("seasonal follow-on: %w", err)
	}

	actor := app.Actor{Type: domain.SystemActor.Type, Name: "seasonal_follow_on_worker"}
	meta := map[string]any{"river_job_id": job.ID}
	held := 0
	var failed []error
	for _, id := range ids {
		err := store.Tx(ctx, w.pool, func(tx pgx.Tx) error {
			notice, err := w.subs.MoveToFollowOn(ctx, tx, id, job.Args.ProductID, actor, meta)
			if err != nil || notice == nil {
				return err
			}
			_, err = w.client.InsertTx(ctx, tx, SubscriptionChangedArgsFrom(*notice), nil)
			return err
		})
		if errors.Is(err, app.ErrSubscriptionRenewing) {
			held++
			continue
		}
		if err != nil {
			// Carry on: one subscriber the follow-on can't take must not
			// keep the rest on a coffee that's gone. The job retries.
			failed = append(failed, fmt.Errorf("subscription %s: %w", id, err))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("seasonal follow-on: %d of %d not moved: %w", len(failed), len(ids), errors.Join(failed...))
	}
	if held > 0 {
		logging.FromContext(ctx).InfoContext(ctx, "seasonal follow-on waiting on charges",
			"product_id", job.Args.ProductID, "held", held)
		return river.JobSnooze(followOnRetryAfter)
	}
	return nil
}
