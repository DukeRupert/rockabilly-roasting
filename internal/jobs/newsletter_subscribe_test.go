package jobs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/newsletter"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/testutil"
)

// listmonkStub answers every public subscription with status and records each
// request as "email|name".
func listmonkStub(t *testing.T, status int) (*newsletter.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/public/subscription", r.URL.Path)
		var body struct {
			Email string `json:"email"`
			Name  string `json:"name"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		mu.Lock()
		got = append(got, body.Email+"|"+body.Name)
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return newsletter.New(srv.URL, "test-list-uuid"), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

func committedCustomer(t *testing.T) *domain.Customer {
	t.Helper()
	ctx := context.Background()
	tx, err := testPool(t).Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck
	c := testutil.CreateCustomer(t, tx, testutil.WithEmail(uuid.NewString()+"@example.com"))
	require.NoError(t, tx.Commit(ctx))
	return c
}

func newsletterJob(customerID uuid.UUID) *river.Job[jobs.NewsletterSubscribeArgs] {
	return &river.Job[jobs.NewsletterSubscribeArgs]{
		JobRow: &rivertype.JobRow{ID: 1, Kind: jobs.NewsletterSubscribeArgs{}.Kind()},
		Args:   jobs.NewsletterSubscribeArgs{CustomerID: customerID, OrderID: uuid.New()},
	}
}

// The worker subscribes the customer's email under their name; an address
// listmonk refuses (malformed or blocklisted) and a customer who is gone both
// finish without a retry; an outage is returned so River retries.
func TestNewsletterSubscribeWorker(t *testing.T) {
	customers := app.NewCustomerService(store.NewCustomerStore(), audit.NewAuditWriter(), metrics.NewRegistry())

	tests := []struct {
		name       string
		status     int
		gone       bool
		wantErr    bool
		wantCalled bool
	}{
		{name: "subscribes the customer's email", status: http.StatusOK, wantCalled: true},
		{name: "a refused address is finished, not retried", status: http.StatusUnprocessableEntity, wantCalled: true},
		{name: "an outage is retried", status: http.StatusBadGateway, wantErr: true, wantCalled: true},
		{name: "a customer who is gone is finished", status: http.StatusOK, gone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nl, got := listmonkStub(t, tt.status)
			w := jobs.NewNewsletterSubscribeWorker(customers, testPool(t), nl)

			id := uuid.New()
			var want string
			if !tt.gone {
				c := committedCustomer(t)
				id = c.ID
				want = c.Email + "|" + strings.TrimSpace(c.FirstName+" "+c.LastName)
				require.NotEqual(t, c.Email+"|", want, "fixture customer needs a name")
			}

			err := w.Work(t.Context(), newsletterJob(id))
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
			if tt.wantCalled {
				assert.Equal(t, []string{want}, got())
			} else {
				assert.Empty(t, got())
			}
		})
	}
}

// Every subscribe is queued unique by its args, so one order's repeated
// confirmations queue one job.
func TestNewsletterSubscribeInsertOpts(t *testing.T) {
	opts := jobs.NewsletterSubscribeInsertOpts()
	require.NotNil(t, opts)
	assert.True(t, opts.UniqueOpts.ByArgs)
}
