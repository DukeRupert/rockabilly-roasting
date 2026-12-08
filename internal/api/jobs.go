package api

import (
	"encoding/json"
	"net/http"
	"time"
)

var jobRoutes = []Route{
	{
		Name: "jobs.dead", Method: http.MethodGet, Path: "/api/v1/jobs/dead",
		Summary: "Background jobs that ran out of retries, newest failure first.", Perm: "jobs:view",
		Params: listParams(
			Param{Name: "kind", In: "query", Type: "string", Help: "only jobs of this kind, e.g. qb_create_invoice"},
		),
	},
}

// DeadJob is a background job River gave up on. Args are its arguments, with
// any field named like a secret replaced.
type DeadJob struct {
	ID          int64           `json:"id"`
	Kind        string          `json:"kind"`
	Queue       string          `json:"queue"`
	Attempt     int             `json:"attempt"`
	MaxAttempts int             `json:"max_attempts"`
	LastError   string          `json:"last_error"`
	Args        json.RawMessage `json:"args"`
	CreatedAt   time.Time       `json:"created_at"`
	FinalizedAt time.Time       `json:"finalized_at"`
}
