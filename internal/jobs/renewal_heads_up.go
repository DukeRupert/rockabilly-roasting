package jobs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/logging"
)

// RenewalHeadsUpWorker runs the daily sweep that emails each customer three
// days before their renewal. Thin: the service picks, claims and sends.
type RenewalHeadsUpWorker struct {
	river.WorkerDefaults[RenewalHeadsUpArgs]
	subscriptions *app.SubscriptionService
	pool          *pgxpool.Pool
	loc           *time.Location
}

// NewRenewalHeadsUpWorker creates a new RenewalHeadsUpWorker. loc is the
// merchant zone, which decides what "three days from today" means.
func NewRenewalHeadsUpWorker(subscriptions *app.SubscriptionService, pool *pgxpool.Pool, loc *time.Location) *RenewalHeadsUpWorker {
	return &RenewalHeadsUpWorker{subscriptions: subscriptions, pool: pool, loc: loc}
}

// Work sends today's heads-ups. A failed send is returned so River retries;
// the sends that went are marked and won't repeat.
func (w *RenewalHeadsUpWorker) Work(ctx context.Context, job *river.Job[RenewalHeadsUpArgs]) error {
	sent, err := w.subscriptions.SendRenewalHeadsUps(ctx, w.pool, time.Now(), w.loc)
	logging.FromContext(ctx).InfoContext(ctx, "renewal heads-up sweep", "sent", sent, "river_job_id", job.ID)
	return err
}
