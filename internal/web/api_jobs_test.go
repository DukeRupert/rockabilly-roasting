package web

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/redact"
	"github.com/dukerupert/hiri/internal/store"
)

// A magic-link email that ran out of retries: its arguments carry the
// customer's sign-in token, and its last error names a label-style URL and a
// QuickBooks path with the realm id.
const (
	deadSignInLink = "SIGNIN-7f3a9c"
	deadRealmID    = "9341457814175528"
	deadLabelPath  = "abc123-label.pdf"
)

func insertDeadSignInJob(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) int64 {
	t.Helper()
	lastError := `fetch https://files.example.com/` + deadLabelPath + `?sig=1: then Post "https://quickbooks.api.intuit.com/v3/company/` + deadRealmID + `/invoice": dial tcp: i/o timeout`
	var id int64
	require.NoError(t, q.QueryRow(context.Background(), `
		INSERT INTO river_job (kind, args, state, attempt, max_attempts, errors, finalized_at, attempted_at)
		VALUES ('magic_link_send', $1, 'discarded', 25, 25,
		        ARRAY[jsonb_build_object('at', now(), 'attempt', 25, 'error', $2::text)], now(), now())
		RETURNING id`,
		`{"customer_id":"c1","raw_token":"`+deadSignInLink+`"}`, lastError).Scan(&id))
	return id
}

// jobs.dead hands out a failed job's arguments without its secrets, and its
// error with every URL cut to its host.
func TestAPIJobsDead_Redacted(t *testing.T) {
	d := newAPITestDeps()
	withRiver(t, d)
	id := insertDeadSignInJob(t, testPool)
	t.Cleanup(func() { _, _ = testPool.Exec(context.Background(), `DELETE FROM river_job WHERE id = $1`, id) })

	w := agentRead(t, d, "/api/v1/jobs/dead?kind=magic_link_send&limit=200")
	for _, secret := range []string{deadSignInLink, deadRealmID, deadLabelPath} {
		assert.NotContains(t, w.Body.String(), secret)
	}
	var got api.List[api.DeadJob]
	decodeAPI(t, w, &got)
	var job *api.DeadJob
	for i := range got.Items {
		if got.Items[i].ID == id {
			job = &got.Items[i]
		}
	}
	require.NotNil(t, job)
	assert.Contains(t, string(job.Args), `"customer_id":"c1"`)
	assert.Contains(t, job.LastError, "https://quickbooks.api.intuit.com/"+redact.Value)
	assert.Contains(t, job.LastError, "dial tcp: i/o timeout")
}

// deletingRetrier stands in for River's client: dismissing deletes the row.
type deletingRetrier struct{}

func (deletingRetrier) RetryJob(context.Context, pgx.Tx, int64) error { return nil }
func (deletingRetrier) DeleteJob(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, id)
	return err
}

// Dismissing a failed sign-in email keeps the record of what was thrown away
// in the audit log, but never the customer's sign-in token, the label URL or
// the realm id: the audit log is kept for years and read by more people than
// the failed-jobs page.
func TestDismissDeadJob_StoresNoSecrets(t *testing.T) {
	d := newAPITestDeps()
	withRiver(t, d)
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck

	id := insertDeadSignInJob(t, tx)
	svc := app.NewJobHealthService(store.NewJobStore(), deletingRetrier{}, audit.NewAuditWriter())
	require.NoError(t, svc.DismissDeadJob(ctx, tx, id, app.Actor{Type: domain.AuditActorTypeSystem, Name: "tester"}))

	var metadata string
	require.NoError(t, tx.QueryRow(ctx, `SELECT metadata::text FROM audit_log
		WHERE action = $1 AND (metadata->>'job_id')::bigint = $2`, audit.AuditJobDismissed, id).Scan(&metadata))
	for _, secret := range []string{deadSignInLink, deadRealmID, deadLabelPath} {
		assert.NotContains(t, metadata, secret)
	}
	assert.Contains(t, metadata, "magic_link_send")
	assert.Contains(t, metadata, `customer_id`)
	assert.True(t, strings.Contains(metadata, "quickbooks.api.intuit.com"), "the error still names the service")
}
