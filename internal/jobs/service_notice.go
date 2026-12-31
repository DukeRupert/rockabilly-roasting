package jobs

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/dukerupert/hiri/internal/app"
)

// ServiceNoticeArgs emails one maintenance notice to a client and a technician.
type ServiceNoticeArgs struct {
	NoticeID uuid.UUID `json:"notice_id"`
}

// Kind returns the job kind identifier.
func (ServiceNoticeArgs) Kind() string { return "service_notice" }

// ServiceNoticeReplyArgs tells the technician what the client answered.
type ServiceNoticeReplyArgs struct {
	NoticeID uuid.UUID `json:"notice_id"`
}

// Kind returns the job kind identifier.
func (ServiceNoticeReplyArgs) Kind() string { return "service_notice_reply" }

// ServiceNoticeWorker sends notices. Registered on every instance, like the
// other service workers: the module is a runtime toggle and the service method
// returns early when it is off.
type ServiceNoticeWorker struct {
	river.WorkerDefaults[ServiceNoticeArgs]
	notices *app.ServiceNoticeService
	pool    *pgxpool.Pool
}

// NewServiceNoticeWorker creates a new ServiceNoticeWorker.
func NewServiceNoticeWorker(notices *app.ServiceNoticeService, pool *pgxpool.Pool) *ServiceNoticeWorker {
	return &ServiceNoticeWorker{notices: notices, pool: pool}
}

// Work sends the notice.
func (w *ServiceNoticeWorker) Work(ctx context.Context, job *river.Job[ServiceNoticeArgs]) error {
	return w.notices.SendNotice(ctx, w.pool, job.Args.NoticeID)
}

// ServiceNoticeReplyWorker sends replies.
type ServiceNoticeReplyWorker struct {
	river.WorkerDefaults[ServiceNoticeReplyArgs]
	notices *app.ServiceNoticeService
	pool    *pgxpool.Pool
}

// NewServiceNoticeReplyWorker creates a new ServiceNoticeReplyWorker.
func NewServiceNoticeReplyWorker(notices *app.ServiceNoticeService, pool *pgxpool.Pool) *ServiceNoticeReplyWorker {
	return &ServiceNoticeReplyWorker{notices: notices, pool: pool}
}

// Work sends the reply.
func (w *ServiceNoticeReplyWorker) Work(ctx context.Context, job *river.Job[ServiceNoticeReplyArgs]) error {
	return w.notices.SendReply(ctx, w.pool, job.Args.NoticeID)
}
