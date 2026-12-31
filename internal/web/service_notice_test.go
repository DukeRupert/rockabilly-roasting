package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/store"
)

// replyEnqueuer accepts the one job answering a notice queues.
type replyEnqueuer struct{ app.JobEnqueuer }

func (replyEnqueuer) EnqueueServiceNoticeReply(context.Context, pgx.Tx, uuid.UUID) error { return nil }

// The links in a notice, through the whole router: they are public, so the
// token is all that stands in front of them.
func TestServiceNoticeLinks(t *testing.T) {
	ctx := t.Context()
	d := newAdminGateDeps()
	d.OrderActionSigner = auth.NewOrderActionSigner("test-secret")
	writer := audit.NewAuditWriter()
	tickets := app.NewServiceTicketService(store.NewServiceTicketStore(), store.NewEquipmentStore(), writer)
	d.ServiceNoticeService = app.NewServiceNoticeService(app.ServiceNoticeDeps{
		Notices: store.NewServiceNoticeStore(), Technicians: store.NewTechnicianStore(), Customers: store.NewCustomerStore(),
		Users: store.NewCustomerUserStore(), Settings: store.NewSettingsStore(), Tickets: tickets, Modules: d.ModuleService,
		Plans: app.NewServicePlanService(store.NewServicePlanStore(), store.NewEquipmentStore(), writer),
		Audit: writer, Signer: d.OrderActionSigner, Email: app.EmailEnv{StoreName: "North Fork"}, ContactEmail: "hello@example.test",
	}).WithEnqueuer(replyEnqueuer{})

	setModule := func(on bool) {
		_, err := testPool.Exec(context.Background(), `UPDATE modules SET enabled = $1 WHERE key = $2`, on, string(domain.ModuleEquipmentService))
		require.NoError(t, err)
		require.NoError(t, store.Tx(context.Background(), testPool, func(tx pgx.Tx) error { return d.ModuleService.Refresh(context.Background(), tx) }))
	}
	setModule(true)
	t.Cleanup(func() { setModule(false) })

	customer := commitCustomer(t, true)
	var techID, machineID, planID, taskID, assignmentID, dueID uuid.UUID
	for _, step := range []struct {
		into *uuid.UUID
		sql  string
		args func() []any
	}{
		{&techID, `INSERT INTO technicians (name, email) VALUES ('Dana', $1) RETURNING id`, func() []any { return []any{uuid.NewString() + "@tech.test"} }},
		{&machineID, `INSERT INTO equipment (customer_id, category, make, model, ownership, status, technician_id)
			VALUES ($1, 'espresso_machine', 'La Marzocco', 'Linea PB', 'customer', 'active', $2) RETURNING id`, func() []any { return []any{customer.ID, techID} }},
		{&planID, `INSERT INTO service_plans (name) VALUES ($1) RETURNING id`, func() []any { return []any{uuid.NewString()} }},
		{&taskID, `INSERT INTO service_plan_tasks (plan_id, name, instructions, interval_days, lead_days) VALUES ($1, 'Full service', 'Secret shop procedure', 90, 14) RETURNING id`, func() []any { return []any{planID} }},
		{&assignmentID, `INSERT INTO equipment_service_plans (equipment_id, plan_id, starts_on) VALUES ($1, $2, now() - interval '90 days') RETURNING id`, func() []any { return []any{machineID, planID} }},
		{&dueID, `INSERT INTO service_maintenance_due (assignment_id, task_id, equipment_id, due_on) VALUES ($1, $2, $3, now()) RETURNING id`, func() []any { return []any{assignmentID, taskID, machineID} }},
	} {
		require.NoError(t, testPool.QueryRow(ctx, step.sql, step.args()...).Scan(step.into), step.sql)
	}
	var notice *domain.ServiceNotice
	require.NoError(t, store.Tx(ctx, testPool, func(tx pgx.Tx) error {
		var err error
		notice, err = store.NewServiceNoticeStore().Create(ctx, tx, store.CreateServiceNoticeParams{
			CustomerID: customer.ID, TechnicianID: &techID, DueIDs: []uuid.UUID{dueID}})
		return err
	}))
	client, job := d.ServiceNoticeService.ClientToken(notice.ID), d.ServiceNoticeService.JobToken(notice.JobKey)

	router := NewRouter(d)
	get := func(path, token string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path+"?t="+url.QueryEscape(token), nil))
		return w
	}
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	column := func(name string) (set bool) {
		require.NoError(t, testPool.QueryRow(ctx, `SELECT `+name+` IS NOT NULL FROM service_notices WHERE id = $1`, notice.ID).Scan(&set))
		return set
	}

	page := get("/service/notice", client)
	require.Equal(t, http.StatusOK, page.Code, page.Body.String())
	assert.Contains(t, page.Body.String(), "La Marzocco Linea PB")
	assert.Contains(t, page.Body.String(), "will be billed", "no contract, and they must know before they say yes")
	assert.NotContains(t, page.Body.String(), "Secret shop procedure")
	assert.NotContains(t, page.Body.String(), "Rockabilly")
	assert.Equal(t, "noindex", page.Header().Get("X-Robots-Tag"))
	assert.Contains(t, page.Header().Get("Cache-Control"), "no-store")
	assert.False(t, column("seen_at"), "a mail scanner opening the link is not the client reading it")

	sheet := get("/service/job", job)
	require.Equal(t, http.StatusOK, sheet.Code)
	assert.Contains(t, sheet.Body.String(), "Secret shop procedure")

	expired := d.OrderActionSigner.SignFor(auth.OrderActionServiceNotice, notice.ID, time.Now().Add(-2*time.Hour), time.Hour)
	assert.Equal(t, http.StatusGone, get("/service/notice", expired).Code)
	for name, w := range map[string]*httptest.ResponseRecorder{
		"forged":                   get("/service/notice", client+"x"),
		"missing":                  get("/service/notice", ""),
		"technician's link there":  get("/service/notice", job),
		"client's link there":      get("/service/job", client),
		"answer with expired link": post("/service/notice", url.Values{"t": {expired}, "response": {"accepted"}}),
		"answer with job link":     post("/service/notice", url.Values{"t": {job}, "response": {"accepted"}}),
		"not an answer":            post("/service/notice", url.Values{"t": {client}, "response": {"perhaps"}}),
	} {
		assert.GreaterOrEqual(t, w.Code, 400, name)
		assert.Less(t, w.Code, 500, name)
	}
	assert.False(t, column("response"), "none of those answered for the client")

	assert.Equal(t, http.StatusNoContent, post("/service/notice/seen", url.Values{"t": {client}}).Code)
	assert.True(t, column("seen_at"))

	yes := post("/service/notice", url.Values{"t": {client}, "response": {"accepted"}, "preferred_days": {"Tuesday"}, "note": {"typed and abandoned"}})
	require.Equal(t, http.StatusOK, yes.Code, yes.Body.String())
	assert.Contains(t, yes.Body.String(), "You said: Tuesday")
	sheet = get("/service/job", job)
	assert.Contains(t, sheet.Body.String(), "Tuesday")
	assert.NotContains(t, sheet.Body.String(), "typed and abandoned")
	assert.Equal(t, http.StatusConflict, post("/service/notice", url.Values{"t": {client}, "response": {"declined"}}).Code)

	setModule(false)
	assert.Equal(t, http.StatusBadRequest, get("/service/notice", client).Code, "links close with the module")
}

// Demo controls answer as the client, so on a real shop they must not exist.
func TestDemoControlsAreOffByDefault(t *testing.T) {
	d := newAdminGateDeps()
	for _, h := range []http.HandlerFunc{d.handleAdminMaintenanceRun, d.handleAdminServiceNoticeOpen} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.SetPathValue("id", uuid.NewString())
		w := httptest.NewRecorder()
		h(w, r)
		assert.Equal(t, http.StatusNotFound, w.Code)
	}
}
