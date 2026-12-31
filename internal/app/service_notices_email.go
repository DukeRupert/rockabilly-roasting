package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/emailtemplates"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/store"
)

// SendNotice emails a notice to the client and to whoever does the work.
//
// The two halves are independent. Each is recorded the moment it lands, so a
// retry after one failed sends only the other, and a bad client address does
// not keep the technician from hearing about the job.
//
// Two phases, the RenewalService pattern: read in one transaction, send outside
// any, record in another.
func (s *ServiceNoticeService) SendNotice(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) error {
	var v *ServiceNoticeView
	var to []string
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		// Asked again here, not only when the notice was made: it may have
		// been held overnight, and switching this off must stop the mail.
		on, err := s.Enabled(ctx, tx)
		if err != nil || !on {
			return err
		}
		v, err = s.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		recipients, err := notificationRecipients(ctx, tx, s.users, &v.Customer)
		if err != nil {
			return err
		}
		to = recipientEmails(recipients)
		return nil
	}); err != nil {
		if errors.Is(err, ErrServiceNoticeNotFound) {
			return nil // the client was deleted; there is nobody to tell
		}
		return fmt.Errorf("load service notice %s: %w", id, err)
	}
	if v == nil || len(v.Rows) == 0 {
		return nil
	}
	if s.email.Mailer == nil || !s.signer.Enabled() {
		slog.WarnContext(ctx, "maintenance notice not sent: email or link signing is not configured", "notice_id", id.String())
		return nil
	}

	var clientErr, techErr error
	if v.Notice.ClientSentAt == nil && v.Notice.Response == "" {
		clientErr = s.send(ctx, pool, v, "service_notice", strings.Join(to, ", "),
			"Your "+noticeMachines(v)+" due for service",
			s.email.BaseURL+"/service/notice?t="+url.QueryEscape(s.ClientToken(id)),
			s.notices.MarkClientSent)
		if clientErr != nil {
			if err := store.Tx(ctx, pool, func(tx pgx.Tx) error { return s.notices.MarkSendFailed(ctx, tx, id) }); err != nil {
				clientErr = errors.Join(clientErr, err)
			}
		}
	}
	if v.Notice.TechnicianSentAt == nil {
		if to := s.technicianAddress(v); to != "" {
			techErr = s.send(ctx, pool, v, "service_job", to,
				"Service due: "+v.CustomerName(), s.jobURL(v), s.notices.MarkTechnicianSent)
		}
	}
	return errors.Join(clientErr, techErr)
}

// SendReply passes the client's answer to whoever does the work.
func (s *ServiceNoticeService) SendReply(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) error {
	var v *ServiceNoticeView
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		on, err := s.Enabled(ctx, tx)
		if err != nil || !on {
			return err
		}
		v, err = s.Get(ctx, tx, id)
		return err
	}); err != nil {
		if errors.Is(err, ErrServiceNoticeNotFound) {
			return nil
		}
		return fmt.Errorf("load service notice %s: %w", id, err)
	}
	if v == nil || v.Notice.Response == "" || s.email.Mailer == nil {
		return nil
	}
	to := s.technicianAddress(v)
	if to == "" {
		slog.WarnContext(ctx, "maintenance reply not emailed: no technician and STAFF_NOTIFICATION_EMAIL is unset", "notice_id", id.String())
		return nil
	}
	subject := v.CustomerName() + " said yes to a service visit"
	if v.Notice.Response == domain.ServiceNoticeDeclined {
		subject = v.CustomerName() + " said not now to a service visit"
	}
	return s.send(ctx, pool, v, "service_job", to, subject, s.jobURL(v), nil)
}

// technicianAddress is who hears about the work: the machine's technician, or
// the shop when it has none.
func (s *ServiceNoticeService) technicianAddress(v *ServiceNoticeView) string {
	if v.Technician != nil {
		return v.Technician.Email
	}
	return s.email.StaffEmail
}

// jobURL is where they go to read it. Somebody who can sign in gets the admin;
// an outside technician gets a signed page of their own.
func (s *ServiceNoticeService) jobURL(v *ServiceNoticeView) string {
	if v.Technician != nil && v.Technician.Outside() {
		return s.email.BaseURL + "/service/job?t=" + url.QueryEscape(s.JobToken(v.Notice.JobKey))
	}
	return s.email.BaseURL + "/admin/service/maintenance"
}

// send renders and sends one message, then records it through sent.
func (s *ServiceNoticeService) send(ctx context.Context, pool *pgxpool.Pool, v *ServiceNoticeView, template, to, subject, link string,
	sent func(context.Context, pgx.Tx, uuid.UUID) error) error {
	html, text, err := s.email.Renderer.Render(template, noticeEmailData(v, link))
	if err == nil {
		_, err = s.email.Mailer.Send(ctx, email.Message{
			From: s.email.FromAddr, To: to, Subject: subject,
			HTML: html, Text: text, Tag: strings.ReplaceAll(template, "_", "-"),
		})
	}
	outcome := "sent"
	if err != nil {
		outcome = "failed"
	}
	if s.metrics != nil {
		s.metrics.EmailsSent.WithLabelValues(template, outcome).Inc()
	}
	if err != nil {
		return fmt.Errorf("send %s: %w", template, err)
	}
	if sent == nil {
		return nil
	}
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error { return sent(ctx, tx, v.Notice.ID) }); err != nil {
		return fmt.Errorf("record %s sent: %w", template, err)
	}
	return nil
}

func noticeEmailData(v *ServiceNoticeView, link string) emailtemplates.ServiceNoticeData {
	d := emailtemplates.ServiceNoticeData{
		Customer:      v.CustomerName(),
		CustomerEmail: v.Customer.Email,
		Phone:         v.CustomerPhone(),
		Site:          v.SiteLabel(),
		Billable:      v.Billable(),
		Response:      string(v.Notice.Response),
		PreferredDays: v.Notice.PreferredDays,
		ResponseNote:  v.Notice.ResponseNote,
		LinkURL:       link,
		ContactEmail:  v.ContactEmail,
		StoreName:     v.StoreName,
	}
	d.PhoneDial = domain.DialNumber(d.Phone)
	if v.Technician != nil {
		d.Technician = v.Technician.Label()
		d.TechnicianPhone = v.Technician.Phone
	}
	for _, r := range v.Rows {
		d.Items = append(d.Items, emailtemplates.ServiceNoticeItem{
			Machine: r.MachineDescription(), Serial: r.EquipmentSerial, Task: r.TaskName,
			DueOn: r.DueOn, Warranty: r.WarrantyRequired,
		})
	}
	return d
}

// noticeMachines is the subject line's noun and verb: "Linea PB is", or
// "machines are" once there is more than one.
func noticeMachines(v *ServiceNoticeView) string {
	first := v.Rows[0]
	for _, r := range v.Rows {
		if r.EquipmentID != first.EquipmentID {
			return "machines are"
		}
	}
	return first.MachineDescription() + " is"
}
