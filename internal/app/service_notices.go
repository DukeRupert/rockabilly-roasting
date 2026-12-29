package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
)

// ServiceNoticeService tells clients their maintenance is due, takes their
// answer, and tells whoever does the work.
//
// A notice covers everything due at one client site for one technician, so a
// cafe with an espresso machine and a grinder gets one email and gives one
// answer. The daily run creates notices (AnnounceDue), a job sends each one
// (SendNotice), the client's signed page answers it (Respond), and a second job
// passes the answer on (SendReply).
//
// Two switches guard every send: the equipment service module, and the shop's
// own "write to clients" setting, which is off by default.
//
// Part of the equipment service module; see docs/equipment-service-module.md.
type ServiceNoticeService struct {
	notices     *store.ServiceNoticeStore
	technicians *store.TechnicianStore
	customers   *store.CustomerStore
	users       *store.CustomerUserStore
	settings    *store.SettingsStore
	plans       *ServicePlanService
	tickets     *ServiceTicketService
	modules     *ModuleService
	audit       *audit.AuditWriter
	metrics     *metrics.Registry
	signer      *auth.OrderActionSigner
	email       EmailEnv
	enqueuer    JobEnqueuer
	// contactEmail is where a client with a question is pointed when the
	// machine has no technician of its own. The mail comes from an address
	// nobody reads.
	contactEmail string
}

// ServiceNoticeDeps is what the service is built from. A struct because there
// are a dozen of them and most are the same shape.
type ServiceNoticeDeps struct {
	Notices      *store.ServiceNoticeStore
	Technicians  *store.TechnicianStore
	Customers    *store.CustomerStore
	Users        *store.CustomerUserStore
	Settings     *store.SettingsStore
	Plans        *ServicePlanService
	Tickets      *ServiceTicketService
	Modules      *ModuleService
	Audit        *audit.AuditWriter
	Metrics      *metrics.Registry
	Signer       *auth.OrderActionSigner
	Email        EmailEnv
	ContactEmail string
}

// NewServiceNoticeService creates a new ServiceNoticeService.
func NewServiceNoticeService(d ServiceNoticeDeps) *ServiceNoticeService {
	return &ServiceNoticeService{
		notices: d.Notices, technicians: d.Technicians, customers: d.Customers, users: d.Users,
		settings: d.Settings, plans: d.Plans, tickets: d.Tickets, modules: d.Modules,
		audit: d.Audit, metrics: d.Metrics, signer: d.Signer, email: d.Email, contactEmail: d.ContactEmail,
	}
}

// WithEnqueuer attaches the job enqueuer, which exists only once the River
// client does.
func (s *ServiceNoticeService) WithEnqueuer(e JobEnqueuer) *ServiceNoticeService {
	s.enqueuer = e
	return s
}

// Identity is the shop name and the address a client can write to, for a page
// with no notice behind it.
func (s *ServiceNoticeService) Identity() (storeName, contactEmail string) {
	return s.email.StoreName, s.contactEmail
}

// serviceNoticeLinkTTL is how long the links in a notice work. Longer than the
// other emailed links because a client answering a maintenance email three weeks
// late is ordinary, and the link can do nothing once the work is closed.
const serviceNoticeLinkTTL = 60 * 24 * time.Hour

// announceLimit caps the jobs one run will announce. The rest go tomorrow.
const announceLimit = 200

// maxNoticeReply bounds the free text a client can send through the link.
const maxNoticeReply = 1000

// ServiceNoticeView is a notice with everything a page or an email says about
// it. Rows are the jobs still waiting; one done or skipped since has gone.
type ServiceNoticeView struct {
	Notice     domain.ServiceNotice
	Customer   domain.Customer
	Technician *domain.Technician
	Address    *domain.Address
	Rows       []domain.MaintenanceDueRow
	// ContactEmail is where the client writes with a question.
	ContactEmail string
	StoreName    string
}

// CustomerName is the client as staff know them.
func (v ServiceNoticeView) CustomerName() string { return digestCustomerName(&v.Customer) }

// CustomerPhone is the number to ring, blank when none was taken.
func (v ServiceNoticeView) CustomerPhone() string { return customerPhone(&v.Customer) }

// SiteLabel is the site on one line, blank when the machines have none.
func (v ServiceNoticeView) SiteLabel() string {
	if v.Address == nil {
		return ""
	}
	parts := []string{v.Address.Line1}
	if v.Address.Line2 != nil && *v.Address.Line2 != "" {
		parts = append(parts, *v.Address.Line2)
	}
	return strings.Join(append(parts, v.Address.City, v.Address.State+" "+v.Address.PostalCode), ", ")
}

// Billable reports whether any of the work is outside a contract, which the
// client has to be told before they say yes.
func (v ServiceNoticeView) Billable() bool {
	for _, r := range v.Rows {
		if !r.Covered() {
			return true
		}
	}
	return false
}

// Answerable reports whether the client still has something to decide.
func (v ServiceNoticeView) Answerable() bool {
	return len(v.Rows) > 0 && v.Notice.Response != domain.ServiceNoticeAccepted
}

// Enabled reports whether this shop writes to clients.
func (s *ServiceNoticeService) Enabled(ctx context.Context, tx pgx.Tx) (bool, error) {
	if s.modules == nil || !s.modules.Enabled(domain.ModuleEquipmentService) {
		return false, nil
	}
	return s.settings.ServiceNoticesEnabled(ctx, tx)
}

// SettingEnabled is the shop's own switch, whatever the module says.
func (s *ServiceNoticeService) SettingEnabled(ctx context.Context, tx pgx.Tx) (bool, error) {
	return s.settings.ServiceNoticesEnabled(ctx, tx)
}

// SetEnabled turns client notices on or off.
func (s *ServiceNoticeService) SetEnabled(ctx context.Context, tx pgx.Tx, on bool, actor Actor) error {
	if on && !s.signer.Enabled() {
		return ErrServiceNoticesNotConfigured
	}
	if err := s.settings.UpdateServiceNoticesEnabled(ctx, tx, on); err != nil {
		return err
	}
	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       audit.AuditServiceNoticesSetting,
		ResourceType: "store_settings",
		Metadata:     map[string]any{"enabled": on},
	}); err != nil {
		return fmt.Errorf("audit service notices setting: %w", err)
	}
	return nil
}

// ClientToken signs the client's link to a notice.
func (s *ServiceNoticeService) ClientToken(noticeID uuid.UUID) string {
	return s.signer.SignFor(auth.OrderActionServiceNotice, noticeID, time.Now(), serviceNoticeLinkTTL)
}

// JobToken signs an outside technician's link to a job.
func (s *ServiceNoticeService) JobToken(jobKey uuid.UUID) string {
	return s.signer.SignFor(auth.OrderActionServiceJob, jobKey, time.Now(), serviceNoticeLinkTTL)
}

// noticeGroup is what one notice covers.
type noticeGroup struct {
	customerID, addressID, technicianID uuid.UUID
}

// AnnounceDue writes a notice for every job inside its lead window that nobody
// has been told about, and queues the email.
//
// Safe to repeat: an occurrence can belong to one notice only, enforced by its
// primary key, so a second run finds nothing left. Each notice is its own
// transaction, so one client's failure does not cost the others theirs.
//
// sendNow skips the overnight hold on the email, for a run somebody is watching.
func (s *ServiceNoticeService) AnnounceDue(ctx context.Context, pool *pgxpool.Pool, today time.Time, riverJobID int64, sendNow bool) error {
	var rows []domain.MaintenanceDueRow
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		on, err := s.Enabled(ctx, tx)
		if err != nil || !on {
			return err
		}
		if !s.signer.Enabled() {
			slog.WarnContext(ctx, "maintenance notices are on but ORDER_ACTION_SECRET is unset, so none were sent")
			return nil
		}
		rows, err = s.plans.ListDue(ctx, tx, store.MaintenanceFilter{
			Scope: store.MaintenanceScopeUnannounced, Now: today, Limit: announceLimit,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list unannounced maintenance: %w", err)
	}

	groups := map[noticeGroup][]domain.MaintenanceDueRow{}
	var order []noticeGroup
	for _, r := range rows {
		g := noticeGroup{customerID: r.CustomerID, addressID: orNil(r.AddressID), technicianID: orNil(r.TechnicianID)}
		if _, seen := groups[g]; !seen {
			order = append(order, g)
		}
		groups[g] = append(groups[g], r)
	}

	var failed int
	var lastErr error
	for _, g := range order {
		if err := s.announceOne(ctx, pool, groups[g], riverJobID, sendNow); err != nil {
			slog.ErrorContext(ctx, "maintenance notice: could not create",
				"customer_id", g.customerID.String(), "error", err.Error())
			failed++
			lastErr = err
		}
	}
	if lastErr != nil {
		// Retried by River; the ones that landed are skipped next time.
		return fmt.Errorf("%d of %d maintenance notices not created: %w", failed, len(order), lastErr)
	}
	return nil
}

func (s *ServiceNoticeService) announceOne(ctx context.Context, pool *pgxpool.Pool, rows []domain.MaintenanceDueRow, riverJobID int64, sendNow bool) error {
	return store.Tx(ctx, pool, func(tx pgx.Tx) error {
		ids := make([]uuid.UUID, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
		}
		notice, err := s.notices.Create(ctx, tx, store.CreateServiceNoticeParams{
			CustomerID:   rows[0].CustomerID,
			AddressID:    rows[0].AddressID,
			TechnicianID: rows[0].TechnicianID,
			DueIDs:       ids,
		})
		if err != nil || notice == nil {
			return err
		}
		if err := s.record(ctx, tx, audit.AuditServiceNoticeCreated, notice.ID, rows, systemActor(),
			map[string]any{"river_job_id": riverJobID}); err != nil {
			return err
		}
		return s.enqueuer.EnqueueServiceNotice(ctx, tx, notice.ID, sendNow)
	})
}

// record writes one audit row per machine a notice covers, so each machine's
// own timeline tells the story.
func (s *ServiceNoticeService) record(ctx context.Context, tx pgx.Tx, action string, noticeID uuid.UUID, rows []domain.MaintenanceDueRow, actor Actor, extra map[string]any) error {
	done := map[uuid.UUID]bool{}
	for _, r := range rows {
		if done[r.EquipmentID] {
			continue
		}
		done[r.EquipmentID] = true
		meta := map[string]any{"notice_id": noticeID.String(), "customer_id": r.CustomerID.String()}
		for k, v := range extra {
			meta[k] = v
		}
		if err := s.audit.Record(ctx, tx, audit.AuditEntry{
			ActorType:    actor.Type,
			ActorID:      actor.ID,
			ActorName:    actor.Name,
			Action:       action,
			ResourceType: "equipment",
			ResourceID:   r.EquipmentID,
			Metadata:     meta,
		}); err != nil {
			return fmt.Errorf("audit %s: %w", action, err)
		}
	}
	return nil
}

func orNil(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

// view loads everything there is to say about a notice.
func (s *ServiceNoticeService) view(ctx context.Context, tx pgx.Tx, n *domain.ServiceNotice) (*ServiceNoticeView, error) {
	v := &ServiceNoticeView{Notice: *n, ContactEmail: s.contactEmail, StoreName: s.email.StoreName}
	customer, err := s.customers.GetByID(ctx, tx, n.CustomerID)
	if err != nil {
		return nil, fmt.Errorf("load notice customer: %w", err)
	}
	v.Customer = *customer
	if n.TechnicianID != nil {
		t, err := s.technicians.GetByID(ctx, tx, *n.TechnicianID)
		if err != nil {
			return nil, fmt.Errorf("load notice technician: %w", err)
		}
		// Somebody who has left is nobody's contact.
		if t.Active {
			v.Technician = t
		}
	}
	if n.AddressID != nil {
		addresses, err := s.customers.ListAddresses(ctx, tx, n.CustomerID)
		if err != nil {
			return nil, fmt.Errorf("load notice address: %w", err)
		}
		for i := range addresses {
			if addresses[i].ID == *n.AddressID {
				v.Address = &addresses[i]
			}
		}
	}
	v.Rows, err = s.plans.ListDue(ctx, tx, store.MaintenanceFilter{NoticeID: &n.ID, Now: time.Now()})
	if err != nil {
		return nil, fmt.Errorf("load notice jobs: %w", err)
	}
	return v, nil
}

// Get loads a notice for the holder of its signed link.
func (s *ServiceNoticeService) Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*ServiceNoticeView, error) {
	n, err := s.notices.GetByID(ctx, tx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrServiceNoticeNotFound
		}
		return nil, err
	}
	return s.view(ctx, tx, n)
}

// GetJob loads a job for the technician holding its link.
//
// Three things have to hold, and all of them can stop being true after the
// email went: the key is still current, the technician is still active, and the
// machine is still theirs. Machines handed to somebody else drop off the page.
func (s *ServiceNoticeService) GetJob(ctx context.Context, tx pgx.Tx, jobKey uuid.UUID) (*ServiceNoticeView, error) {
	n, err := s.notices.GetByJobKey(ctx, tx, jobKey)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrServiceNoticeNotFound
		}
		return nil, err
	}
	v, err := s.view(ctx, tx, n)
	if err != nil {
		return nil, err
	}
	if v.Technician == nil {
		return nil, ErrServiceNoticeNotFound
	}
	mine := v.Rows[:0]
	for _, r := range v.Rows {
		if r.TechnicianID != nil && *r.TechnicianID == v.Technician.ID {
			mine = append(mine, r)
		}
	}
	v.Rows = mine
	if len(v.Rows) == 0 {
		return nil, ErrServiceNoticeClosed
	}
	return v, nil
}

// Banner returns the notice a signed-in client should be asked about, or nil.
func (s *ServiceNoticeService) Banner(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) (*ServiceNoticeView, error) {
	on, err := s.Enabled(ctx, tx)
	if err != nil || !on || !s.signer.Enabled() {
		return nil, err
	}
	n, err := s.notices.LatestUnansweredForCustomer(ctx, tx, customerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return s.view(ctx, tx, n)
}

// MarkSeen records that the notice was in front of the client.
func (s *ServiceNoticeService) MarkSeen(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return s.notices.MarkSeen(ctx, tx, id)
}

// Respond takes the client's answer.
//
// Yes opens a ticket for each job that has none and adds a note to each that
// was already booked. No records why and leaves the work due.
//
// The notice row is locked first, so a double click is two answers in a row
// rather than two at once: the second finds the first and returns quietly. A
// client may change a no to a yes, because that is the answer everybody wants
// and the page still offers it. Changing a yes to a no is refused: a visit is
// being arranged, and undoing that is a conversation.
func (s *ServiceNoticeService) Respond(ctx context.Context, tx pgx.Tx, id uuid.UUID, response domain.ServiceNoticeResponse, preferredDays, note string) (*ServiceNoticeView, error) {
	if !response.Valid() {
		return nil, ErrInvalidServiceNoticeResponse
	}
	preferredDays, note = clip(preferredDays), clip(note)

	n, err := s.notices.GetForUpdate(ctx, tx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrServiceNoticeNotFound
		}
		return nil, err
	}
	if n.Response == response {
		return s.view(ctx, tx, n)
	}
	if n.Response == domain.ServiceNoticeAccepted {
		return nil, ErrServiceNoticeAccepted
	}
	v, err := s.view(ctx, tx, n)
	if err != nil {
		return nil, err
	}
	if len(v.Rows) == 0 {
		return nil, ErrServiceNoticeClosed
	}

	actor := Actor{Type: domain.AuditActorTypeCustomer, ID: &v.Customer.ID, Name: v.Customer.Email}
	action := audit.AuditServiceNoticeDeclined
	if response == domain.ServiceNoticeAccepted {
		action = audit.AuditServiceNoticeAccepted
		for _, row := range v.Rows {
			if err := s.schedule(ctx, tx, row, preferredDays, note, actor); err != nil {
				return nil, err
			}
		}
	}
	if err := s.notices.Respond(ctx, tx, id, response, preferredDays, note); err != nil {
		return nil, err
	}
	if err := s.record(ctx, tx, action, id, v.Rows, actor,
		map[string]any{"preferred_days": preferredDays, "note": note}); err != nil {
		return nil, err
	}
	if err := s.enqueuer.EnqueueServiceNoticeReply(ctx, tx, id); err != nil {
		return nil, fmt.Errorf("enqueue service notice reply: %w", err)
	}

	n, err = s.notices.GetByID(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, tx, n)
}

// schedule turns a yes into something in the work queue.
func (s *ServiceNoticeService) schedule(ctx context.Context, tx pgx.Tx, row domain.MaintenanceDueRow, preferredDays, note string, actor Actor) error {
	ticketID := orNil(row.TicketID)
	if row.TicketID == nil {
		dueOn, equipmentID := row.DueOn, row.EquipmentID
		ticket, err := s.tickets.Open(ctx, tx, OpenTicketParams{
			CustomerID:   row.CustomerID,
			EquipmentID:  &equipmentID,
			AddressID:    row.AddressID,
			Title:        row.TaskName + " — " + row.MachineDescription(),
			Description:  maintenanceTicketBody(row),
			Severity:     domain.ServiceSeverityRoutine,
			ScheduledFor: &dueOn,
			// The page told them so before they said yes.
			Billable: !row.Covered(),
		}, actor)
		if err != nil {
			return err
		}
		if err := s.plans.AttachTicket(ctx, tx, row.ID, ticket.ID); err != nil {
			return err
		}
		ticketID = ticket.ID
	}

	body := "Client agreed to schedule this visit."
	if preferredDays != "" {
		body += "\nBest days: " + preferredDays
	}
	if note != "" {
		body += "\nNote: " + note
	}
	_, err := s.tickets.AddNote(ctx, tx, AddNoteParams{
		TicketID:        ticketID,
		Kind:            domain.ServiceNoteKindCustomerReport,
		Body:            body,
		CustomerVisible: true,
	}, actor)
	return err
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxNoticeReply {
		return string(r[:maxNoticeReply])
	}
	return s
}

// resendGrace is how long an unsent notice is left to its own queued job before
// "Send again" will queue another. Longer than the overnight hold.
const resendGrace = 12 * time.Hour

// Resend sends a notice again and starts its clock over.
//
// It goes to whoever looks after the machine now. If that has changed, the
// previous technician's link stops working and the new one is told.
func (s *ServiceNoticeService) Resend(ctx context.Context, tx pgx.Tx, id uuid.UUID, actor Actor) error {
	on, err := s.Enabled(ctx, tx)
	if err != nil {
		return err
	}
	if !on {
		return ErrServiceNoticesOff
	}
	n, err := s.notices.GetForUpdate(ctx, tx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrServiceNoticeNotFound
		}
		return err
	}
	if n.Response == domain.ServiceNoticeAccepted {
		return ErrServiceNoticeAccepted
	}
	// Queued and not yet gone, which is also what the second half of a double
	// click finds.
	if n.State() == domain.ServiceNoticeStateNotSent && time.Since(n.UpdatedAt) < resendGrace {
		return ErrServiceNoticeSending
	}
	v, err := s.view(ctx, tx, n)
	if err != nil {
		return err
	}
	if len(v.Rows) == 0 {
		return ErrServiceNoticeClosed
	}
	if err := s.notices.Reopen(ctx, tx, id, v.Rows[0].TechnicianID); err != nil {
		return err
	}
	if err := s.record(ctx, tx, audit.AuditServiceNoticeResent, id, v.Rows, actor, nil); err != nil {
		return err
	}
	return s.enqueuer.EnqueueServiceNotice(ctx, tx, id, true)
}
