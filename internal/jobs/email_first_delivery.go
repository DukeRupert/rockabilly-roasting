package jobs

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/dukerupert/hiri/internal/app"
)

// FirstDeliveryEmailWorker delegates to OrderService.SendFirstDeliveryEmail.
type FirstDeliveryEmailWorker struct {
	river.WorkerDefaults[FirstDeliveryEmailArgs]
	orders *app.OrderService
	pool   *pgxpool.Pool
}

// NewFirstDeliveryEmailWorker creates a new FirstDeliveryEmailWorker.
func NewFirstDeliveryEmailWorker(orders *app.OrderService, pool *pgxpool.Pool) *FirstDeliveryEmailWorker {
	return &FirstDeliveryEmailWorker{orders: orders, pool: pool}
}

// Work sends the email, or does nothing when it already went.
func (w *FirstDeliveryEmailWorker) Work(ctx context.Context, job *river.Job[FirstDeliveryEmailArgs]) error {
	return w.orders.SendFirstDeliveryEmail(ctx, w.pool, job.Args.OrderID, job.Args.CustomerID)
}
