// Command demo-seed fills a demo database with a made-up roaster, its clients
// and their machines, for showing the equipment service module.
//
// It works only on a database whose name ends in _demo, and does nothing to one
// that already has staff in it. Run it through mage demo and mage demoReset.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/store"
)

const (
	staffEmail = "owner@northfork.example"
	password   = "northfork-demo"
)

func main() {
	prepare := flag.Bool("prepare", false, "create the database if it is missing, and stop")
	reset := flag.Bool("reset", false, "delete the database, and stop")
	flag.Parse()
	if err := run(context.Background(), *prepare, *reset); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, prepare, reset bool) error {
	cfg, err := pgx.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		return fmt.Errorf("read DATABASE_URL: %w", err)
	}
	if !strings.HasSuffix(cfg.Database, "_demo") {
		return fmt.Errorf("database %q is not a demo: its name must end in _demo", cfg.Database)
	}
	if prepare || reset {
		return manage(ctx, cfg, reset)
	}

	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(ctx) //nolint:errcheck // exiting
	var staff int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM staff`).Scan(&staff); err != nil {
		return fmt.Errorf("look for earlier demo data: %w", err)
	}
	if staff == 0 {
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return seed(ctx, tx) }); err != nil {
			return err
		}
	}
	fmt.Printf("Demo ready. Staff sign in: %s / %s\nClient sign in: %s / %s\n", staffEmail, password, clientEmail(), password)
	return nil
}

// manage creates or drops the database, from the server's own postgres one.
func manage(ctx context.Context, cfg *pgx.ConnConfig, drop bool) error {
	name := pgx.Identifier{cfg.Database}.Sanitize()
	admin := cfg.Copy()
	admin.Database = "postgres"
	conn, err := pgx.ConnectConfig(ctx, admin)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(ctx) //nolint:errcheck // exiting
	if drop {
		_, err := conn.Exec(ctx, `DROP DATABASE IF EXISTS `+name)
		return err
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, cfg.Database).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		_, err = conn.Exec(ctx, `CREATE DATABASE `+name)
	}
	return err
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func clientEmail() string {
	return domain.NormalizeEmail(envOr("DEMO_CLIENT_EMAIL", "maya@bluebird.example"))
}

// quietEnqueuer drops the emails that answering a notice would send: the seeded
// history happened before the demo starts.
type quietEnqueuer struct{ app.JobEnqueuer }

func (quietEnqueuer) EnqueueServiceNotice(context.Context, pgx.Tx, uuid.UUID, bool) error {
	return nil
}
func (quietEnqueuer) EnqueueServiceNoticeReply(context.Context, pgx.Tx, uuid.UUID) error { return nil }
func (quietEnqueuer) EnqueueServiceTicketOpened(context.Context, pgx.Tx, uuid.UUID, bool) error {
	return nil
}

type client struct {
	company, first, last, email, phone, line1, city, zip string
}

type machine struct {
	client      int
	category    domain.EquipmentCategory
	make, model string
	serial      string
	// plan is an index into plans, -1 for none; dueIn is days from today.
	plan, dueIn int
	covered     bool
	warranty    bool
	technician  int
	// notice is the state its client's notice has reached, blank for none.
	notice domain.ServiceNoticeState
	// sentAgo is how many days ago that notice went.
	sentAgo    int
	days, note string
}

func seed(ctx context.Context, tx pgx.Tx) error {
	now := time.Now()
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	writer, reg := audit.NewAuditWriter(), metrics.NewRegistry()

	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	hash := string(hashed)
	var ownerID, samID uuid.UUID
	for _, s := range []struct {
		email, name, role string
		id                *uuid.UUID
	}{{staffEmail, "Alex Moreno", "admin", &ownerID}, {"sam@northfork.example", "Sam Ortiz", "fulfillment", &samID}} {
		if err := tx.QueryRow(ctx, `INSERT INTO staff (email, name, password_hash, role) VALUES ($1, $2, $3, $4) RETURNING id`,
			s.email, s.name, hash, s.role).Scan(s.id); err != nil {
			return fmt.Errorf("seed staff: %w", err)
		}
	}
	owner := app.Actor{Type: domain.AuditActorTypeStaff, ID: &ownerID, Name: "Alex Moreno"}

	if _, err := tx.Exec(ctx, `UPDATE modules SET enabled = true WHERE key = $1`, string(domain.ModuleEquipmentService)); err != nil {
		return fmt.Errorf("switch on the module: %w", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE store_settings SET service_notices_enabled = true`)
	if err != nil || tag.RowsAffected() == 0 {
		return fmt.Errorf("switch on notices (%d rows): %w", tag.RowsAffected(), err)
	}

	modules := app.NewModuleService(store.NewModuleStore(), writer)
	if err := modules.Refresh(ctx, tx); err != nil {
		return err
	}
	equipmentStore, noticeStore := store.NewEquipmentStore(), store.NewServiceNoticeStore()
	equipment := app.NewEquipmentService(equipmentStore, writer)
	tickets := app.NewServiceTicketService(store.NewServiceTicketStore(), equipmentStore, writer)
	plans := app.NewServicePlanService(store.NewServicePlanStore(), equipmentStore, writer)
	technicians := app.NewTechnicianService(store.NewTechnicianStore(), writer)
	notices := app.NewServiceNoticeService(app.ServiceNoticeDeps{
		Notices: noticeStore, Technicians: store.NewTechnicianStore(), Customers: store.NewCustomerStore(),
		Users: store.NewCustomerUserStore(), Settings: store.NewSettingsStore(), Plans: plans, Tickets: tickets,
		Modules: modules, Audit: writer, Metrics: reg, Signer: auth.NewOrderActionSigner(os.Getenv("ORDER_ACTION_SECRET")),
	}).WithEnqueuer(quietEnqueuer{})

	var techs []*domain.Technician
	for _, p := range []app.TechnicianParams{
		{Name: "Sam Ortiz", Email: "sam@northfork.example", Phone: "503-555-0110", StaffID: &samID},
		{Name: "Dana Reyes", Company: "Cascade Espresso Repair", Email: envOr("DEMO_TECH_EMAIL", "dana@cascade.example"), Phone: "503-555-0142"},
	} {
		t, err := technicians.Create(ctx, tx, p, owner)
		if err != nil {
			return fmt.Errorf("seed technician: %w", err)
		}
		techs = append(techs, t)
	}

	planSpecs := []struct {
		name, category, task, instructions string
		interval, lead                     int
		warranty                           bool
	}{
		{"Espresso quarterly", "espresso_machine", "Quarterly service", "Replace group gaskets and screens. Check pump pressure and boiler temperature.", 90, 14, false},
		{"Espresso annual, manufacturer warranty", "espresso_machine", "Annual warranty service", "Descale check, safety valve test, replace vacuum breaker. Photograph the gauge readings.", 365, 30, true},
		{"Grinder burrs", "grinder", "Burr check", "Measure burr wear and recalibrate. Replace burrs if worn.", 180, 14, false},
	}
	var planIDs []uuid.UUID
	for _, p := range planSpecs {
		plan, err := plans.CreatePlan(ctx, tx, app.CreateServicePlanParams{Name: p.name, Category: domain.EquipmentCategory(p.category)}, owner)
		if err != nil {
			return fmt.Errorf("seed plan: %w", err)
		}
		if _, err := plans.AddTask(ctx, tx, app.AddPlanTaskParams{PlanID: plan.ID, Name: p.task, Instructions: p.instructions,
			IntervalDays: p.interval, LeadDays: p.lead, WarrantyRequired: p.warranty}, owner); err != nil {
			return fmt.Errorf("seed plan task: %w", err)
		}
		planIDs = append(planIDs, plan.ID)
	}

	clients := []client{
		{"Bluebird Cafe", "Maya", "Lindqvist", clientEmail(), "503-555-0151", "418 Alder St", "Portland", "97204"},
		{"Copper Kettle", "Jonah", "Pike", "jonah@copperkettle.example", "503-555-0162", "2210 Hawthorne Blvd", "Portland", "97214"},
		{"The Reading Room", "Priya", "Nair", "priya@readingroom.example", "503-555-0173", "77 Mill Ave", "Hood River", "97031"},
		{"Harbor Street Bakery", "Tomas", "Weller", "tomas@harborstreet.example", "503-555-0184", "9 Harbor St", "Astoria", "97103"},
		{"Second Shift Diner", "Bea", "Calloway", "bea@secondshift.example", "503-555-0195", "1300 Foundry Rd", "Salem", "97301"},
		{"Lantern Books & Coffee", "Ivo", "Marsh", "ivo@lantern.example", "503-555-0106", "54 Oak St", "Corvallis", "97330"},
		{"Millrace Hotel", "Renee", "Abbott", "renee@millrace.example", "503-555-0117", "600 River Rd", "Bend", "97701"},
	}
	type place struct{ customer, address uuid.UUID }
	var places []place
	for _, c := range clients {
		var p place
		if err := tx.QueryRow(ctx, `INSERT INTO customers (email, email_verified, password_hash, first_name, last_name, phone, company_name, account_type, wholesale_status)
			VALUES ($1, true, $2, $3, $4, $5, $6, 'wholesale', 'approved') RETURNING id`,
			c.email, hash, c.first, c.last, c.phone, c.company).Scan(&p.customer); err != nil {
			return fmt.Errorf("seed client %s: %w", c.company, err)
		}
		if err := tx.QueryRow(ctx, `INSERT INTO addresses (customer_id, first_name, last_name, line1, city, state, postal_code, country_code, is_default)
			VALUES ($1, $2, $3, $4, $5, 'OR', $6, 'US', true) RETURNING id`,
			p.customer, c.first, c.last, c.line1, c.city, c.zip).Scan(&p.address); err != nil {
			return fmt.Errorf("seed address %s: %w", c.company, err)
		}
		places = append(places, p)
	}

	const espresso, grinder = domain.EquipmentCategoryEspressoMachine, domain.EquipmentCategoryGrinder
	for _, mc := range []machine{
		// Due and not yet announced: what "Run today's check" picks up.
		{client: 0, category: espresso, make: "La Marzocco", model: "Linea PB", serial: "DEMO-LM-1001", plan: 0, dueIn: 5, technician: 1},
		{client: 0, category: grinder, make: "Mahlkönig", model: "E65S", serial: "DEMO-MK-2001", plan: 2, dueIn: 60, technician: 1},
		// One of each answer.
		{client: 1, category: espresso, make: "Rancilio", model: "Classe 7", serial: "DEMO-RA-3001", plan: 0, dueIn: 4, covered: true, technician: 0,
			notice: domain.ServiceNoticeStateAccepted, sentAgo: 2, days: "Tuesday or Wednesday, before 10"},
		{client: 2, category: espresso, make: "La Marzocco", model: "Strada", serial: "DEMO-LM-1002", plan: 1, dueIn: -12, warranty: true, technician: 1,
			notice: domain.ServiceNoticeStateDeclined, sentAgo: 3, note: "Closed for a refit. Try us in three weeks."},
		{client: 3, category: espresso, make: "Rancilio", model: "Classe 5", serial: "DEMO-RA-3002", plan: 0, dueIn: -3, technician: 0,
			notice: domain.ServiceNoticeStateSent, sentAgo: 8},
		{client: 4, category: espresso, make: "La Marzocco", model: "Linea Classic", serial: "DEMO-LM-1003", plan: 0, dueIn: 6, technician: 0,
			notice: domain.ServiceNoticeStateSeen, sentAgo: 1},
		{client: 5, category: grinder, make: "Mahlkönig", model: "EK43", serial: "DEMO-MK-2002", plan: 2, dueIn: 2, technician: 1,
			notice: domain.ServiceNoticeStateFailed, sentAgo: 1},
		// Looked after and quiet, for the manufacturer page.
		{client: 6, category: espresso, make: "La Marzocco", model: "KB90", serial: "DEMO-LM-1004", plan: 1, dueIn: 140, covered: true, warranty: true, technician: 0},
		{client: 6, category: espresso, make: "Rancilio", model: "Classe 7", serial: "DEMO-RA-3003", plan: 1, dueIn: 210, covered: true, warranty: true, technician: 0},
		{client: 1, category: espresso, make: "Rancilio", model: "Silvia Pro X", serial: "DEMO-RA-3004", plan: -1, technician: 0},
	} {
		at := places[mc.client]
		params := app.RegisterEquipmentParams{
			CustomerID: at.customer, AddressID: &at.address, Category: mc.category, Make: mc.make, Model: mc.model,
			SerialNumber: mc.serial, Ownership: domain.EquipmentOwnershipCustomer, TechnicianID: &techs[mc.technician].ID,
		}
		installed := today.AddDate(-1, -2, 0)
		params.InstalledOn = &installed
		if mc.warranty {
			expires := today.AddDate(1, 0, 0)
			params.WarrantyExpiresOn = &expires
		}
		e, err := equipment.Register(ctx, tx, params, owner)
		if err != nil {
			return fmt.Errorf("seed machine %s: %w", mc.serial, err)
		}
		if mc.plan < 0 {
			continue
		}
		if _, err := plans.AssignPlan(ctx, tx, app.AssignServicePlanParams{
			EquipmentID: e.ID, PlanID: planIDs[mc.plan], UnderContract: mc.covered,
			StartsOn: today.AddDate(0, 0, mc.dueIn-planSpecs[mc.plan].interval),
		}, today, owner); err != nil {
			return fmt.Errorf("seed schedule %s: %w", mc.serial, err)
		}
		if mc.notice != "" {
			if err := seedNotice(ctx, tx, notices, noticeStore, e, mc, now); err != nil {
				return fmt.Errorf("seed notice %s: %w", mc.serial, err)
			}
		}
	}
	return nil
}

// seedNotice writes a notice that has already got somewhere. Answers go through
// the service, so an accepted one has a real ticket; the dates are moved back
// afterwards.
func seedNotice(ctx context.Context, tx pgx.Tx, svc *app.ServiceNoticeService, notices *store.ServiceNoticeStore, e *domain.Equipment, mc machine, now time.Time) error {
	var dueID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM service_maintenance_due WHERE equipment_id = $1`, e.ID).Scan(&dueID); err != nil {
		return err
	}
	n, err := notices.Create(ctx, tx, store.CreateServiceNoticeParams{
		CustomerID: e.CustomerID, AddressID: e.AddressID, TechnicianID: e.TechnicianID, DueIDs: []uuid.UUID{dueID}})
	if err != nil {
		return err
	}
	switch mc.notice {
	case domain.ServiceNoticeStateAccepted:
		_, err = svc.Respond(ctx, tx, n.ID, domain.ServiceNoticeAccepted, mc.days, "")
	case domain.ServiceNoticeStateDeclined:
		_, err = svc.Respond(ctx, tx, n.ID, domain.ServiceNoticeDeclined, "", mc.note)
	case domain.ServiceNoticeStateSeen:
		err = svc.MarkSeen(ctx, tx, n.ID)
	}
	if err != nil {
		return err
	}
	sent := now.Add(-time.Duration(mc.sentAgo) * 24 * time.Hour)
	later := sent.Add(5 * time.Hour)
	_, err = tx.Exec(ctx, `UPDATE service_notices SET created_at = $2::timestamptz, technician_sent_at = $2, send_count = 1,
		client_sent_at = CASE WHEN $4 THEN NULL ELSE $2::timestamptz END, send_failed_at = CASE WHEN $4 THEN $2::timestamptz END,
		seen_at = CASE WHEN seen_at IS NULL THEN NULL ELSE $3::timestamptz END,
		responded_at = CASE WHEN responded_at IS NULL THEN NULL ELSE $3::timestamptz END WHERE id = $1`,
		n.ID, sent, later, mc.notice == domain.ServiceNoticeStateFailed)
	return err
}
