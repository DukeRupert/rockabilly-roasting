package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/admin"
)

// The staff half of maintenance notices: technicians, sending again, the
// nameplate scan, and the manufacturer view. Part of the equipment service
// module; see docs/equipment-service-module.md.

// --- Technicians ---

func (d *Deps) handleAdminTechnicianList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	staffName, staffRole := staffNameRole(r)
	props := admin.TechnicianListProps{
		StaffName: staffName, StaffRole: staffRole,
		CanWrite: staffCan(r, auth.PermWriteService), Flash: settingsFlash(r),
	}
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		if props.Technicians, err = d.TechnicianService.List(ctx, tx, false); err != nil {
			return err
		}
		staff, err := d.StaffService.List(ctx, tx, 200, 0)
		if err != nil {
			return err
		}
		for _, s := range staff {
			// An agent is a program, and a program does not service machines.
			if s.IsActive && s.Role != domain.StaffRoleAgent {
				props.Staff = append(props.Staff, admin.EquipmentOption{ID: s.ID, Label: s.Name})
			}
		}
		props.Nav, err = d.serviceNav(ctx, tx)
		return err
	}); err != nil {
		Error(w, r, err)
		return
	}
	w.Header().Add("Vary", "HX-Request")
	if IsHTMX(r) {
		admin.TechnicianListContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	admin.TechnicianList(props).Render(ctx, w) //nolint:errcheck
}

const techniciansPath = "/admin/service/technicians"

func technicianParams(r *http.Request) app.TechnicianParams {
	return app.TechnicianParams{
		Name: r.PostFormValue("name"), Company: r.PostFormValue("company"),
		Email: r.PostFormValue("email"), Phone: r.PostFormValue("phone"),
		StaffID: parseOptionalUUID(r.PostFormValue("staff_id")),
		Active:  r.PostFormValue("active") == "1",
	}
}

func (d *Deps) handleAdminTechnicianCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var t *domain.Technician
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		t, err = d.TechnicianService.Create(ctx, tx, technicianParams(r), staffActor(r))
		return err
	}); err != nil {
		d.redirectOrFail(w, r, techniciansPath, err)
		return
	}
	redirectFlash(w, r, techniciansPath, t.Name+" is on the list. Pick them on a machine to give them its jobs.")
}

func (d *Deps) handleAdminTechnicianUpdate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, r, app.ErrTechnicianNotFound)
		return
	}
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, err := d.TechnicianService.Update(ctx, tx, id, technicianParams(r), staffActor(r))
		return err
	}); err != nil {
		d.redirectOrFail(w, r, techniciansPath, err)
		return
	}
	redirectFlash(w, r, techniciansPath, "Saved.")
}

// --- Notices ---

func (d *Deps) handleAdminServiceNoticeResend(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, r, app.ErrServiceNoticeNotFound)
		return
	}
	back := maintenancePath(r.PostFormValue("scope"))
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.ServiceNoticeService.Resend(ctx, tx, id, staffActor(r))
	}); err != nil {
		d.redirectOrFail(w, r, back, err)
		return
	}
	redirectFlash(w, r, back, "On its way again. Their five days to answer start over.")
}

// handleAdminServiceNoticesToggle is the switch on Settings, Service.
func (d *Deps) handleAdminServiceNoticesToggle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	on := r.PostFormValue("enabled") == "1"
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.ServiceNoticeService.SetEnabled(ctx, tx, on, staffActor(r))
	}); err != nil {
		d.redirectOrFail(w, r, "/admin/settings/service", err)
		return
	}
	msg := "Client notices are off. Nobody will be written to."
	if on {
		msg = "Client notices are on. The first ones go out after the next overnight check."
	}
	redirectFlash(w, r, "/admin/settings/service", msg)
}

// handleAdminMaintenanceRun runs the overnight check now. Demo mode only: on a
// real shop the check runs once a night and an impatient click would write to
// real clients.
func (d *Deps) handleAdminMaintenanceRun(w http.ResponseWriter, r *http.Request) {
	if !d.DemoMode {
		http.NotFound(w, r)
		return
	}
	if _, err := d.RiverClient.Insert(r.Context(), jobs.ServiceMaintenanceSweepArgs{SendNow: true}, nil); err != nil {
		Error(w, r, err)
		return
	}
	redirectFlash(w, r, "/admin/service/maintenance", "Today's check is running. Refresh in a few seconds.")
}

// handleAdminServiceNoticeOpen opens a client's or technician's own page, so a
// demo can show both sides without waiting on an inbox. Demo mode only: these
// links let whoever holds one answer as the client.
func (d *Deps) handleAdminServiceNoticeOpen(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if !d.DemoMode || err != nil {
		http.NotFound(w, r)
		return
	}
	var view *app.ServiceNoticeView
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		view, err = d.ServiceNoticeService.Get(ctx, tx, id)
		return err
	}); err != nil {
		Error(w, r, err)
		return
	}
	target := "/service/notice?t=" + d.ServiceNoticeService.ClientToken(id)
	if r.PathValue("who") == "technician" {
		target = "/service/job?t=" + d.ServiceNoticeService.JobToken(view.Notice.JobKey)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// --- Nameplate scan ---

// maxNameplatePhotoBytes is far above what the form sends, which is redrawn to
// 1600 pixels first.
const maxNameplatePhotoBytes = 5 << 20

// handleAdminEquipmentScan reads a nameplate photo and answers with the fields
// it found. It saves nothing to the register.
func (d *Deps) handleAdminEquipmentScan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body) //nolint:errcheck
	}
	fail := func(status int, msg string) { answer(status, map[string]string{"error": msg}) }

	if !d.NameplateService.Enabled() {
		fail(http.StatusServiceUnavailable, "Scanning is not set up on this server.")
		return
	}
	file, _, err := r.FormFile("photo")
	if err != nil {
		fail(http.StatusBadRequest, "That photo did not arrive. Try again with a smaller one.")
		return
	}
	defer file.Close() //nolint:errcheck // read-only
	image, err := io.ReadAll(io.LimitReader(file, maxNameplatePhotoBytes+1))
	if err != nil || len(image) > maxNameplatePhotoBytes {
		fail(http.StatusRequestEntityTooLarge, "That photo is too big. Try a smaller one.")
		return
	}
	scan, err := d.NameplateService.Scan(ctx, image)
	if err != nil {
		if errors.Is(err, app.ErrNameplateUnreadable) {
			msg := app.ErrNameplateUnreadable.Error()
			fail(http.StatusUnprocessableEntity, strings.ToUpper(msg[:1])+msg[1:]+".")
			return
		}
		logging.FromContext(ctx).ErrorContext(ctx, "nameplate scan failed", "error", err.Error())
		fail(http.StatusBadGateway, "The scanner is not answering. Type the details in for now.")
		return
	}
	answer(http.StatusOK, scan)
}

// handleAdminEquipmentPhoto opens the photo a machine's details were read from.
func (d *Deps) handleAdminEquipmentPhoto(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		Error(w, r, app.ErrEquipmentNotFound)
		return
	}
	var equipment *domain.Equipment
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		equipment, err = d.EquipmentService.GetByID(ctx, tx, id)
		return err
	}); err != nil {
		Error(w, r, err)
		return
	}
	url, err := d.NameplateService.PhotoURL(ctx, equipment.NameplatePhotoKey)
	if err != nil {
		Error(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	http.Redirect(w, r, url, http.StatusSeeOther)
}

// --- Manufacturers ---

func (d *Deps) handleAdminServiceManufacturers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	staffName, staffRole := staffNameRole(r)
	props := admin.ServiceManufacturersProps{StaffName: staffName, StaffRole: staffRole}
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		if props.Makes, err = d.EquipmentService.SummaryByMake(ctx, tx, d.merchantToday()); err != nil {
			return err
		}
		props.Nav, err = d.serviceNav(ctx, tx)
		return err
	}); err != nil {
		Error(w, r, err)
		return
	}
	w.Header().Add("Vary", "HX-Request")
	if IsHTMX(r) {
		admin.ServiceManufacturersContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	admin.ServiceManufacturers(props).Render(ctx, w) //nolint:errcheck
}
