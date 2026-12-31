package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

// The links in a maintenance notice. Public, and authorized by a signed token:
// a cafe manager answering on a phone has no session, and an outside technician
// has no account at all.
//
// GET changes nothing, for the reason undo_skip.go gives: mail scanners open
// every link. That includes "seen", which a script on the page reports once it
// is on screen, so a scanner's fetch does not tell the shop its client has read
// the notice.

// serviceLinkHeaders keeps these pages out of caches and search engines, and
// the token out of the Referer header sent to other sites.
func serviceLinkHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Robots-Tag", "noindex")
}

func (d *Deps) verifyServiceToken(token string, purpose auth.OrderActionPurpose) (uuid.UUID, error) {
	if d.OrderActionSigner == nil || !d.ModuleService.Enabled(domain.ModuleEquipmentService) {
		return uuid.Nil, auth.ErrInvalidOrderActionToken
	}
	return d.OrderActionSigner.Verify(token, purpose, time.Now())
}

// handleServiceNotice shows a client what is due.
func (d *Deps) handleServiceNotice(w http.ResponseWriter, r *http.Request) {
	serviceLinkHeaders(w)
	token := r.URL.Query().Get("t")
	view, err := d.loadServiceLink(r.Context(), token, auth.OrderActionServiceNotice, d.ServiceNoticeService.Get)
	if err != nil {
		d.serviceLinkProblem(w, r, err)
		return
	}
	storefront.ServiceNoticePage(serviceNoticeProps(view, token)).Render(r.Context(), w) //nolint:errcheck
}

// handleServiceJob shows an outside technician one job.
func (d *Deps) handleServiceJob(w http.ResponseWriter, r *http.Request) {
	serviceLinkHeaders(w)
	view, err := d.loadServiceLink(r.Context(), r.URL.Query().Get("t"), auth.OrderActionServiceJob, d.ServiceNoticeService.GetJob)
	if err != nil {
		d.serviceLinkProblem(w, r, err)
		return
	}
	storefront.ServiceJobPage(serviceNoticeProps(view, "")).Render(r.Context(), w) //nolint:errcheck
}

func (d *Deps) loadServiceLink(ctx context.Context, token string, purpose auth.OrderActionPurpose,
	get func(context.Context, pgx.Tx, uuid.UUID) (*app.ServiceNoticeView, error)) (*app.ServiceNoticeView, error) {
	id, err := d.verifyServiceToken(token, purpose)
	if err != nil {
		return nil, err
	}
	var view *app.ServiceNoticeView
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		view, txErr = get(ctx, tx, id)
		return txErr
	})
	return view, err
}

// handleServiceNoticeSeen records that the notice was on somebody's screen.
func (d *Deps) handleServiceNoticeSeen(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := d.verifyServiceToken(r.PostFormValue("t"), auth.OrderActionServiceNotice)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return d.ServiceNoticeService.MarkSeen(ctx, tx, id)
	}); err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "maintenance notice: could not record seen", "error", err.Error())
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleServiceNoticeRespond takes a client's yes or not now, from the emailed
// page or from the banner in their account.
func (d *Deps) handleServiceNoticeRespond(w http.ResponseWriter, r *http.Request) {
	serviceLinkHeaders(w)
	ctx := r.Context()
	token := r.PostFormValue("t")
	id, err := d.verifyServiceToken(token, auth.OrderActionServiceNotice)
	if err != nil {
		d.serviceLinkProblem(w, r, err)
		return
	}
	response := domain.ServiceNoticeResponse(r.PostFormValue("response"))
	// One form holds both fields, so take only the one that goes with the
	// button: days typed before changing to "not now" are not an answer.
	var days, note string
	if response == domain.ServiceNoticeAccepted {
		days = r.PostFormValue("preferred_days")
	} else {
		note = r.PostFormValue("note")
	}

	var view *app.ServiceNoticeView
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		view, txErr = d.ServiceNoticeService.Respond(ctx, tx, id, response, days, note)
		return txErr
	}); err != nil {
		if r.PostFormValue("from") == "account" && expectedFailure(err) {
			equipmentRedirect(w, r, "error", "That service has already been answered or taken care of.")
			return
		}
		d.serviceLinkProblem(w, r, err)
		return
	}

	if r.PostFormValue("from") == "account" {
		msg := "Thanks. We'll contact you to agree a time."
		if view.Notice.Response == domain.ServiceNoticeDeclined {
			msg = "Got it, not now. We've passed that on."
		}
		equipmentRedirect(w, r, "success", msg)
		return
	}
	storefront.ServiceNoticePage(serviceNoticeProps(view, token)).Render(ctx, w) //nolint:errcheck
}

// serviceLinkProblem says what happened in words the holder of a genuine link
// can use. A forged link and a deleted notice get the same answer.
func (d *Deps) serviceLinkProblem(w http.ResponseWriter, r *http.Request, err error) {
	status, heading, message := http.StatusBadRequest, "That link didn't work", "Try opening it again from the email."
	switch {
	case errors.Is(err, auth.ErrOrderActionTokenExpired):
		status, heading, message = http.StatusGone, "That link has expired", "Ask for a fresh one and we'll send it over."
	case errors.Is(err, app.ErrServiceNoticeClosed):
		status, heading, message = http.StatusConflict, "Nothing left to do here", "This work has been done, or it has moved to somebody else."
	case errors.Is(err, app.ErrServiceNoticeAccepted):
		status, heading, message = http.StatusConflict, "You've already said yes", "A visit is being arranged. Get in touch if you need to change it."
	case errors.Is(err, auth.ErrInvalidOrderActionToken), errors.Is(err, app.ErrServiceNoticeNotFound),
		errors.Is(err, app.ErrInvalidServiceNoticeResponse):
	default:
		Error(w, r, err)
		return
	}
	storeName, contact := d.ServiceNoticeService.Identity()
	w.WriteHeader(status)
	storefront.ServiceLinkProblemPage(storeName, contact, heading, message).Render(r.Context(), w) //nolint:errcheck
}

func serviceNoticeProps(v *app.ServiceNoticeView, token string) storefront.ServiceNoticeProps {
	p := storefront.ServiceNoticeProps{
		Token: token, StoreName: v.StoreName, ContactEmail: v.ContactEmail,
		Customer: v.CustomerName(), CustomerPhone: v.CustomerPhone(), CustomerEmail: v.Customer.Email,
		Site: v.SiteLabel(), Rows: v.Rows, Billable: v.Billable(),
		Response: v.Notice.Response, PreferredDays: v.Notice.PreferredDays, ResponseNote: v.Notice.ResponseNote,
	}
	if v.Technician != nil {
		p.Technician, p.TechnicianPhone = v.Technician.Label(), v.Technician.Phone
	}
	return p
}

// serviceBanner is the notice to put in front of a signed-in client, or nil.
//
// Never an error: a cafe that came to order coffee must not be stopped by a
// reminder that would not load.
func (d *Deps) serviceBanner(ctx context.Context, customerID uuid.UUID) *storefront.ServiceNoticeProps {
	if d.ServiceNoticeService == nil {
		return nil
	}
	var view *app.ServiceNoticeView
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		view, txErr = d.ServiceNoticeService.Banner(ctx, tx, customerID)
		return txErr
	}); err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "maintenance banner: could not load", "error", err.Error())
		return nil
	}
	if view == nil || !view.Answerable() {
		return nil
	}
	props := serviceNoticeProps(view, d.ServiceNoticeService.ClientToken(view.Notice.ID))
	props.InAccount = true
	return &props
}
