package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/emailtemplates"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/vision"
	"github.com/dukerupert/hiri/internal/store"
)

// Notices open their own transactions from the pool, like the sweep that makes
// them, so these fixtures are committed and torn down.

// flakySender fails for one address, so a half-sent notice can be arranged.
type flakySender struct {
	*email.TestSender
	failFor string
}

func (f *flakySender) Send(ctx context.Context, m email.Message) (*email.SendResult, error) {
	if f.failFor != "" && m.To == f.failFor {
		return nil, errors.New("mailbox on fire")
	}
	return f.TestSender.Send(ctx, m)
}

type noticeFixture struct {
	svc      *app.ServiceNoticeService
	enq      *fakeEnqueuer
	mail     *flakySender
	customer uuid.UUID
	machine  uuid.UUID
	techID   uuid.UUID
}

// noticeSetup is one client with one machine overdue for service, looked after
// by an outside technician, at a shop with notices switched on.
func noticeSetup(t *testing.T, covered bool) *noticeFixture {
	t.Helper()
	ctx := t.Context()
	plans := sweepService(t, ctx)
	tickets, _ := notifyingService(t, ctx, true)
	modules := app.NewModuleService(store.NewModuleStore(), audit.NewAuditWriter())
	require.NoError(t, store.Tx(ctx, testPool, func(tx pgx.Tx) error { return modules.Refresh(ctx, tx) }))

	_, err := testPool.Exec(ctx, `UPDATE store_settings SET service_notices_enabled = true`)
	require.NoError(t, err)
	renderer, err := emailtemplates.New(time.UTC)
	require.NoError(t, err)

	f := &noticeFixture{enq: &fakeEnqueuer{}, mail: &flakySender{TestSender: email.NewTestSender()}}
	f.svc = app.NewServiceNoticeService(app.ServiceNoticeDeps{
		Notices: store.NewServiceNoticeStore(), Technicians: store.NewTechnicianStore(),
		Customers: store.NewCustomerStore(), Users: store.NewCustomerUserStore(), Settings: store.NewSettingsStore(),
		Plans: plans, Tickets: tickets, Modules: modules, Audit: audit.NewAuditWriter(), Metrics: metrics.NewRegistry(),
		Signer: auth.NewOrderActionSigner("test-secret"),
		Email: app.EmailEnv{Mailer: f.mail, Renderer: renderer, FromAddr: "shop@example.test",
			BaseURL: "https://example.test", StoreName: "North Fork", StaffEmail: "crew@example.test"},
		ContactEmail: "hello@example.test",
	}).WithEnqueuer(f.enq)

	f.customer = commitCustomer(t, ctx)
	f.techID = f.addTechnician(t, "Dana")
	f.machine = f.addMachine(t, covered, 10)
	t.Cleanup(func() {
		ctx := context.Background()
		//nolint:errcheck // teardown
		testPool.Exec(ctx, `UPDATE store_settings SET service_notices_enabled = false`)
		//nolint:errcheck // teardown
		testPool.Exec(ctx, `DELETE FROM service_tickets WHERE customer_id = $1`, f.customer)
	})
	return f
}

func (f *noticeFixture) addTechnician(t *testing.T, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testPool.Exec(t.Context(), `INSERT INTO technicians (id, name, company, email) VALUES ($1, $2, 'Outside Co', $3)`,
		id, name, id.String()+"@tech.test")
	require.NoError(t, err)
	t.Cleanup(func() {
		//nolint:errcheck // teardown
		testPool.Exec(context.Background(), `DELETE FROM technicians WHERE id = $1`, id)
	})
	return id
}

// addMachine registers one whose yearly service was due overdueDays ago.
func (f *noticeFixture) addMachine(t *testing.T, covered bool, overdueDays int) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	id := commitMachine(t, ctx, f.customer)
	_, err := testPool.Exec(ctx, `UPDATE equipment SET technician_id = $2 WHERE id = $1`, id, f.techID)
	require.NoError(t, err)
	plan, task := commitPlan(t, ctx, 365, 30)
	assignment := commitAssignment(t, ctx, id, plan, time.Now().AddDate(0, 0, -365-overdueDays), covered)
	_, err = testPool.Exec(ctx, `INSERT INTO service_maintenance_due (assignment_id, task_id, equipment_id, due_on)
		VALUES ($1, $2, $3, $4)`, assignment, task, id, time.Now().AddDate(0, 0, -overdueDays))
	require.NoError(t, err)
	return id
}

func (f *noticeFixture) announce(t *testing.T) {
	t.Helper()
	require.NoError(t, f.svc.AnnounceDue(t.Context(), testPool, time.Now(), 7, false))
}

func (f *noticeFixture) notices(t *testing.T) []domain.ServiceNotice {
	t.Helper()
	rows, err := testPool.Query(t.Context(), `SELECT id FROM service_notices WHERE customer_id = $1 ORDER BY created_at`, f.customer)
	require.NoError(t, err)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	require.NoError(t, err)
	var out []domain.ServiceNotice
	for _, id := range ids {
		require.NoError(t, store.Tx(t.Context(), testPool, func(tx pgx.Tx) error {
			n, err := store.NewServiceNoticeStore().GetByID(t.Context(), tx, id)
			if err == nil {
				out = append(out, *n)
			}
			return err
		}))
	}
	return out
}

func (f *noticeFixture) respond(t *testing.T, id uuid.UUID, r domain.ServiceNoticeResponse, days, note string) (*app.ServiceNoticeView, error) {
	t.Helper()
	var v *app.ServiceNoticeView
	err := store.Tx(t.Context(), testPool, func(tx pgx.Tx) error {
		var err error
		v, err = f.svc.Respond(t.Context(), tx, id, r, days, note)
		return err
	})
	return v, err
}

func (f *noticeFixture) job(t *testing.T, key uuid.UUID) (*app.ServiceNoticeView, error) {
	t.Helper()
	var v *app.ServiceNoticeView
	err := store.Tx(t.Context(), testPool, func(tx pgx.Tx) error {
		var err error
		v, err = f.svc.GetJob(t.Context(), tx, key)
		return err
	})
	return v, err
}

// Two machines at one site are one email and one answer, and running the check
// again tells nobody twice.
func TestNoticeAnnounceIsOnePerSiteAndRepeatable(t *testing.T) {
	f := noticeSetup(t, false)
	f.addMachine(t, false, 3)

	f.announce(t)
	f.announce(t)

	notices := f.notices(t)
	require.Len(t, notices, 1)
	var items int
	require.NoError(t, testPool.QueryRow(t.Context(), `SELECT count(*) FROM service_notice_items WHERE notice_id = $1`, notices[0].ID).Scan(&items))
	assert.Equal(t, 2, items)
	n := 0
	for _, id := range f.enq.notices {
		if id == notices[0].ID {
			n++
		}
	}
	assert.Equal(t, 1, n, "queued once")
}

// Merging this must write to nobody.
func TestNoticeSwitchOffWritesToNobody(t *testing.T) {
	f := noticeSetup(t, false)
	_, err := testPool.Exec(t.Context(), `UPDATE store_settings SET service_notices_enabled = false`)
	require.NoError(t, err)

	f.announce(t)
	assert.Empty(t, f.notices(t))
}

// Switched off after the mail was queued: the queued mail stays home.
func TestNoticeSwitchedOffBeforeSendStaysHome(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	n := f.notices(t)[0]
	_, err := testPool.Exec(t.Context(), `UPDATE store_settings SET service_notices_enabled = false`)
	require.NoError(t, err)

	require.NoError(t, f.svc.SendNotice(t.Context(), testPool, n.ID))
	assert.Empty(t, f.mail.Sent)
}

func TestNoticeSendsClientAndTechnicianOnce(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	id := f.notices(t)[0].ID

	require.NoError(t, f.svc.SendNotice(t.Context(), testPool, id))
	require.Len(t, f.mail.Sent, 2)
	client, tech := f.mail.Sent[0], f.mail.Sent[1]
	assert.Contains(t, client.Text, "https://example.test/service/notice?t=")
	assert.Contains(t, client.HTML, "North Fork")
	assert.Equal(t, f.techID.String()+"@tech.test", tech.To)
	assert.Contains(t, tech.Text, "https://example.test/service/job?t=", "no login, so a signed page")
	assert.NotContains(t, tech.Text, "/service/notice?t=", "the technician must not be handed the client's answer link")

	require.NoError(t, f.svc.SendNotice(t.Context(), testPool, id))
	assert.Len(t, f.mail.Sent, 2, "a repeated job sends nothing again")
	assert.Equal(t, domain.ServiceNoticeStateSent, f.notices(t)[0].State())
}

// One half failing does not cost the other its mail, and the retry sends only
// what is missing.
func TestNoticeRetrySendsOnlyTheHalfThatFailed(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	id := f.notices(t)[0].ID
	require.NoError(t, testPool.QueryRow(t.Context(), `SELECT email FROM customers WHERE id = $1`, f.customer).Scan(&f.mail.failFor))

	require.Error(t, f.svc.SendNotice(t.Context(), testPool, id))
	require.Len(t, f.mail.Sent, 1, "the technician still hears")
	assert.Equal(t, domain.ServiceNoticeStateFailed, f.notices(t)[0].State())

	f.mail.failFor = ""
	require.NoError(t, f.svc.SendNotice(t.Context(), testPool, id))
	require.Len(t, f.mail.Sent, 2)
	assert.Equal(t, domain.ServiceNoticeStateSent, f.notices(t)[0].State(), "a later success clears the failure")
}

// A yes opens one billable ticket carrying the client's days, and a second yes
// changes nothing.
func TestNoticeYesOpensOneTicketHoweverOftenItIsPressed(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	id := f.notices(t)[0].ID

	for range 2 {
		v, err := f.respond(t, id, domain.ServiceNoticeAccepted, "Tuesday before 10", "")
		require.NoError(t, err)
		assert.Equal(t, domain.ServiceNoticeAccepted, v.Notice.Response)
	}

	var tickets int
	var billable bool
	require.NoError(t, testPool.QueryRow(t.Context(),
		`SELECT count(*), bool_and(billable) FROM service_tickets WHERE customer_id = $1`, f.customer).Scan(&tickets, &billable))
	assert.Equal(t, 1, tickets)
	assert.True(t, billable, "no contract, and the page said so")
	var note string
	require.NoError(t, testPool.QueryRow(t.Context(),
		`SELECT string_agg(n.body, '|') FROM service_ticket_notes n JOIN service_tickets s ON s.id = n.ticket_id WHERE s.customer_id = $1`,
		f.customer).Scan(&note))
	assert.Contains(t, note, "Tuesday before 10")
	assert.Equal(t, []uuid.UUID{id}, f.enq.noticeReplies, "the servicer hears once")
}

// A no leaves the work due and can become a yes; a yes cannot become a no.
func TestNoticeNoCanBecomeYesButNotBack(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	id := f.notices(t)[0].ID

	_, err := f.respond(t, id, domain.ServiceNoticeDeclined, "", "Refit until March")
	require.NoError(t, err)
	_, ticketed, pending := pendingDue(t, t.Context(), f.machine)
	assert.True(t, pending)
	assert.False(t, ticketed)

	_, err = f.respond(t, id, domain.ServiceNoticeAccepted, "", "")
	require.NoError(t, err)
	_, err = f.respond(t, id, domain.ServiceNoticeDeclined, "", "")
	require.ErrorIs(t, err, app.ErrServiceNoticeAccepted)
	_, err = f.respond(t, id, "maybe", "", "")
	require.ErrorIs(t, err, app.ErrInvalidServiceNoticeResponse)
}

// Work done in the meantime closes the link rather than reopening the job.
func TestNoticeAnswerAfterTheWorkIsDone(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	_, err := testPool.Exec(t.Context(), `UPDATE service_maintenance_due SET status = 'completed', completed_on = now() WHERE equipment_id = $1`, f.machine)
	require.NoError(t, err)

	_, err = f.respond(t, f.notices(t)[0].ID, domain.ServiceNoticeAccepted, "", "")
	require.ErrorIs(t, err, app.ErrServiceNoticeClosed)
}

// A technician's link shows their jobs and nobody else's, and stops working
// when the machine moves or they leave.
func TestNoticeJobPageIsOnlyTheTechniciansOwn(t *testing.T) {
	f := noticeSetup(t, false)
	other := f.addTechnician(t, "Lee")
	second := f.addMachine(t, false, 2)
	f.announce(t)
	n := f.notices(t)[0]

	_, err := f.job(t, n.ID)
	require.ErrorIs(t, err, app.ErrServiceNoticeNotFound, "the notice id is not the job key")

	reassign := func(machine, tech uuid.UUID) {
		_, err := testPool.Exec(t.Context(), `UPDATE equipment SET technician_id = $2 WHERE id = $1`, machine, tech)
		require.NoError(t, err)
	}
	reassign(second, other)
	v, err := f.job(t, n.JobKey)
	require.NoError(t, err)
	require.Len(t, v.Rows, 1, "the machine handed to somebody else drops off")
	assert.Equal(t, f.machine, v.Rows[0].EquipmentID)

	reassign(f.machine, other)
	_, err = f.job(t, n.JobKey)
	require.ErrorIs(t, err, app.ErrServiceNoticeClosed)

	reassign(f.machine, f.techID)
	_, err = testPool.Exec(t.Context(), `UPDATE technicians SET active = false WHERE id = $1`, f.techID)
	require.NoError(t, err)
	_, err = f.job(t, n.JobKey)
	require.ErrorIs(t, err, app.ErrServiceNoticeNotFound)
}

// Sending again after a machine moves writes to the new technician and closes
// the old one's link.
func TestNoticeResendFollowsTheTechnician(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	n := f.notices(t)[0]
	resend := func() error {
		return store.Tx(t.Context(), testPool, func(tx pgx.Tx) error {
			return f.svc.Resend(t.Context(), tx, n.ID, app.Actor{Type: domain.AuditActorTypeSystem, Name: "test"})
		})
	}
	require.ErrorIs(t, resend(), app.ErrServiceNoticeSending, "still on its way the first time")

	require.NoError(t, f.svc.SendNotice(t.Context(), testPool, n.ID))
	f.mail.Reset()
	other := f.addTechnician(t, "Lee")
	_, err := testPool.Exec(t.Context(), `UPDATE equipment SET technician_id = $2 WHERE id = $1`, f.machine, other)
	require.NoError(t, err)

	require.NoError(t, resend())
	require.NoError(t, f.svc.SendNotice(t.Context(), testPool, n.ID))
	require.Len(t, f.mail.Sent, 2)
	assert.Equal(t, other.String()+"@tech.test", f.mail.Sent[1].To)
	_, err = f.job(t, n.JobKey)
	require.ErrorIs(t, err, app.ErrServiceNoticeNotFound, "the old key is gone")
}

// The rule for "Needs a call" is written twice, once in Go for the row and once
// in SQL for the tab. Every combination has to agree.
func TestNoticeNeedsCallAgreesWithItsQuery(t *testing.T) {
	f := noticeSetup(t, false)
	f.announce(t)
	id := f.notices(t)[0].ID
	plans := newServicePlanService()

	old, recent := "now() - interval '6 days'", "now() - interval '4 days'"
	for _, sent := range []string{"NULL", old, recent} {
		for _, failed := range []string{"NULL", recent} {
			for _, seen := range []string{"NULL", recent} {
				for _, response := range []string{"NULL", "'accepted'", "'declined'"} {
					answered := "NULL"
					if response != "NULL" {
						answered = recent
					}
					_, err := testPool.Exec(t.Context(), `UPDATE service_notices SET client_sent_at = `+sent+`, send_failed_at = `+failed+
						`, seen_at = `+seen+`, response = `+response+`, responded_at = `+answered+` WHERE id = $1`, id)
					require.NoError(t, err)
					var rows []domain.MaintenanceDueRow
					require.NoError(t, store.Tx(t.Context(), testPool, func(tx pgx.Tx) error {
						rows, err = plans.ListDue(t.Context(), tx, store.MaintenanceFilter{
							Scope: store.MaintenanceScopeNeedsCall, CustomerID: &f.customer, Now: time.Now()})
						return err
					}))
					n := f.notices(t)[0]
					assert.Equal(t, n.NeedsCall(time.Now()), len(rows) == 1,
						"sent=%s failed=%s seen=%s response=%s", sent, failed, seen, response)
				}
			}
		}
	}
}

// The banner asks until there is an answer, and only this client.
func TestNoticeBannerStopsOnceAnswered(t *testing.T) {
	f := noticeSetup(t, true)
	stranger := commitCustomer(t, t.Context())
	f.announce(t)
	banner := func(customer uuid.UUID) *app.ServiceNoticeView {
		var v *app.ServiceNoticeView
		require.NoError(t, store.Tx(t.Context(), testPool, func(tx pgx.Tx) error {
			var err error
			v, err = f.svc.Banner(t.Context(), tx, customer)
			return err
		}))
		return v
	}
	require.NotNil(t, banner(f.customer))
	assert.False(t, banner(f.customer).Billable(), "under contract")
	assert.Nil(t, banner(stranger))

	_, err := f.respond(t, f.notices(t)[0].ID, domain.ServiceNoticeDeclined, "", "")
	require.NoError(t, err)
	assert.Nil(t, banner(f.customer))
}

// --- Nameplate scan ---

type stubReader struct{ err error }

func (stubReader) Enabled() bool { return true }
func (s stubReader) Read(context.Context, []byte, string) (*vision.Nameplate, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &vision.Nameplate{Make: "La Marzocco", Model: "Linea PB"}, nil
}

type stubPhotos struct {
	keys []string
	err  error
}

func (s *stubPhotos) PutObject(_ context.Context, key string, _ []byte, _ string) error {
	s.keys = append(s.keys, key)
	return s.err
}
func (s *stubPhotos) PresignGetURL(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://r2.test/" + key, nil
}

func TestNameplateScan(t *testing.T) {
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	photos := &stubPhotos{}
	svc := app.NewNameplateService(stubReader{}, photos)
	scan, err := svc.Scan(t.Context(), png)
	require.NoError(t, err)
	assert.Equal(t, "La Marzocco", scan.Make)
	require.True(t, app.ValidPhotoKey(scan.PhotoKey))
	url, err := svc.PhotoURL(t.Context(), scan.PhotoKey)
	require.NoError(t, err)
	assert.Equal(t, "https://r2.test/"+scan.PhotoKey, url)

	photos.err = errors.New("r2 down")
	scan, err = svc.Scan(t.Context(), png)
	require.NoError(t, err, "the fields are what somebody is waiting for")
	assert.Empty(t, scan.PhotoKey)

	_, err = svc.Scan(t.Context(), bytes.Repeat([]byte("<svg>"), 200))
	require.ErrorIs(t, err, app.ErrNameplateUnreadable, "not a photo")
	_, err = app.NewNameplateService(stubReader{err: vision.ErrUnreadable}, nil).Scan(t.Context(), png)
	require.ErrorIs(t, err, app.ErrNameplateUnreadable)
}

// The key comes back through a form, and the bucket also holds shipping labels.
func TestNameplatePhotoKeyRefusesAnythingElse(t *testing.T) {
	svc := app.NewNameplateService(stubReader{}, &stubPhotos{})
	for _, key := range []string{"", "labels/2026/12/a.pdf", "nameplates/../labels/a.pdf",
		"nameplates/" + uuid.NewString() + ".pdf", "nameplates/" + uuid.NewString() + ".jpg/../../labels/a.pdf",
		"x/nameplates/" + uuid.NewString() + ".jpg", "nameplates/" + uuid.NewString() + ".jpg\n"} {
		assert.False(t, app.ValidPhotoKey(key), key)
		_, err := svc.PhotoURL(t.Context(), key)
		require.ErrorIs(t, err, app.ErrEquipmentNotFound, key)
	}
}
