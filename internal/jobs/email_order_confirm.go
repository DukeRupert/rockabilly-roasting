package jobs

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/dukerupert/hiri/internal/app"
)

// OrderConfirmEmailWorker delegates to OrderService.SendConfirmationEmail.
type OrderConfirmEmailWorker struct {
	river.WorkerDefaults[OrderConfirmEmailArgs]
	orders *app.OrderService
	pool   *pgxpool.Pool
}

// NewOrderConfirmEmailWorker creates a new OrderConfirmEmailWorker.
func NewOrderConfirmEmailWorker(orders *app.OrderService, pool *pgxpool.Pool) *OrderConfirmEmailWorker {
	return &OrderConfirmEmailWorker{orders: orders, pool: pool}
}

// Work processes an order confirmation email job.
func (w *OrderConfirmEmailWorker) Work(ctx context.Context, job *river.Job[OrderConfirmEmailArgs]) error {
	return w.orders.SendConfirmationEmail(ctx, w.pool, job.Args.OrderID, job.Args.CustomerID)
}

// OrderUpdatedEmailWorker delegates to OrderService.SendOrderUpdatedEmail.
type OrderUpdatedEmailWorker struct {
	river.WorkerDefaults[OrderUpdatedEmailArgs]
	orders *app.OrderService
	pool   *pgxpool.Pool
}

// NewOrderUpdatedEmailWorker creates a new OrderUpdatedEmailWorker.
func NewOrderUpdatedEmailWorker(orders *app.OrderService, pool *pgxpool.Pool) *OrderUpdatedEmailWorker {
	return &OrderUpdatedEmailWorker{orders: orders, pool: pool}
}

// Work processes an order-updated email job.
func (w *OrderUpdatedEmailWorker) Work(ctx context.Context, job *river.Job[OrderUpdatedEmailArgs]) error {
	return w.orders.SendOrderUpdatedEmail(ctx, w.pool, job.Args.OrderID, job.Args.CustomerID)
}
