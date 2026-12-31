package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
)

// ServiceNoticeStore persists maintenance notices and what clients said to
// them. Part of the equipment service module.
type ServiceNoticeStore struct{}

// NewServiceNoticeStore creates a new ServiceNoticeStore.
func NewServiceNoticeStore() *ServiceNoticeStore { return &ServiceNoticeStore{} }

const serviceNoticeColumns = `id, customer_id, address_id, technician_id, job_key,
	client_sent_at, technician_sent_at, send_failed_at, send_count, seen_at,
	COALESCE(response, ''), responded_at, preferred_days, response_note, created_at, updated_at`

func scanServiceNotice(row rowScanner) (*domain.ServiceNotice, error) {
	var n domain.ServiceNotice
	var response string
	if err := row.Scan(&n.ID, &n.CustomerID, &n.AddressID, &n.TechnicianID, &n.JobKey,
		&n.ClientSentAt, &n.TechnicianSentAt, &n.SendFailedAt, &n.SendCount, &n.SeenAt,
		&response, &n.RespondedAt, &n.PreferredDays, &n.ResponseNote, &n.CreatedAt, &n.UpdatedAt); err != nil {
		return nil, err
	}
	n.Response = domain.ServiceNoticeResponse(response)
	return &n, nil
}

// CreateServiceNoticeParams is one notice and the due occurrences it covers.
type CreateServiceNoticeParams struct {
	CustomerID   uuid.UUID
	AddressID    *uuid.UUID
	TechnicianID *uuid.UUID
	DueIDs       []uuid.UUID
}

// Create writes a notice for the occurrences nobody has announced yet.
//
// Returns nil when every one of them already has a notice: two runs racing over
// the same morning's work must end with one email, and the loser finding
// nothing left to announce is the ordinary way that resolves.
func (s *ServiceNoticeStore) Create(ctx context.Context, tx pgx.Tx, p CreateServiceNoticeParams) (*domain.ServiceNotice, error) {
	n, err := scanServiceNotice(tx.QueryRow(ctx,
		`INSERT INTO service_notices (customer_id, address_id, technician_id)
		 VALUES ($1, $2, $3) RETURNING `+serviceNoticeColumns,
		p.CustomerID, p.AddressID, p.TechnicianID))
	if err != nil {
		return nil, fmt.Errorf("create service notice: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`INSERT INTO service_notice_items (due_id, notice_id)
		 SELECT unnest($1::uuid[]), $2
		 ON CONFLICT (due_id) DO NOTHING`, p.DueIDs, n.ID)
	if err != nil {
		return nil, fmt.Errorf("create service notice items: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM service_notices WHERE id = $1`, n.ID); err != nil {
			return nil, fmt.Errorf("discard empty service notice: %w", err)
		}
		return nil, nil
	}
	return n, nil
}

func (s *ServiceNoticeStore) get(ctx context.Context, tx pgx.Tx, where string, arg any) (*domain.ServiceNotice, error) {
	n, err := scanServiceNotice(tx.QueryRow(ctx,
		`SELECT `+serviceNoticeColumns+` FROM service_notices WHERE `+where, arg))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		return nil, fmt.Errorf("get service notice: %w", err)
	}
	return n, nil
}

// GetByID returns one notice, unscoped: for staff, jobs, and a signed link that
// names it. Returns pgx.ErrNoRows when there is none.
func (s *ServiceNoticeStore) GetByID(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.ServiceNotice, error) {
	return s.get(ctx, tx, `id = $1`, id)
}

// GetForUpdate locks a notice, so two answers to it are taken one at a time.
func (s *ServiceNoticeStore) GetForUpdate(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.ServiceNotice, error) {
	return s.get(ctx, tx, `id = $1 FOR UPDATE`, id)
}

// GetByJobKey finds a notice by the key in a technician's link.
func (s *ServiceNoticeStore) GetByJobKey(ctx context.Context, tx pgx.Tx, key uuid.UUID) (*domain.ServiceNotice, error) {
	return s.get(ctx, tx, `job_key = $1`, key)
}

// LatestUnansweredForCustomer returns a customer's newest notice that still has
// work waiting and no answer, or pgx.ErrNoRows. What the signed-in banner shows.
func (s *ServiceNoticeStore) LatestUnansweredForCustomer(ctx context.Context, tx pgx.Tx, customerID uuid.UUID) (*domain.ServiceNotice, error) {
	return s.get(ctx, tx, `id = (
		SELECT n.id FROM service_notices n
		  JOIN service_notice_items i ON i.notice_id = n.id
		  JOIN service_maintenance_due d ON d.id = i.due_id AND d.status = 'pending'
		  JOIN equipment_service_plans a ON a.id = d.assignment_id AND a.ended_at IS NULL
		  JOIN equipment e ON e.id = d.equipment_id AND e.status <> 'retired'
		 WHERE n.customer_id = $1 AND n.response IS NULL
		 ORDER BY n.created_at DESC LIMIT 1)`, customerID)
}

func (s *ServiceNoticeStore) exec(ctx context.Context, tx pgx.Tx, what, sql string, args ...any) error {
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// MarkClientSent records that the client's email went.
func (s *ServiceNoticeStore) MarkClientSent(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return s.exec(ctx, tx, "mark service notice sent",
		`UPDATE service_notices
		    SET client_sent_at = now(), send_failed_at = NULL, send_count = send_count + 1, updated_at = now()
		  WHERE id = $1`, id)
}

// MarkTechnicianSent records that the technician's email went.
func (s *ServiceNoticeStore) MarkTechnicianSent(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return s.exec(ctx, tx, "mark service notice technician sent",
		`UPDATE service_notices SET technician_sent_at = now(), updated_at = now() WHERE id = $1`, id)
}

// MarkSendFailed records that the client's email could not be sent.
func (s *ServiceNoticeStore) MarkSendFailed(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return s.exec(ctx, tx, "mark service notice failed",
		`UPDATE service_notices SET send_failed_at = now(), updated_at = now() WHERE id = $1`, id)
}

// MarkSeen records the first time a client had the notice in front of them.
func (s *ServiceNoticeStore) MarkSeen(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	return s.exec(ctx, tx, "mark service notice seen",
		`UPDATE service_notices SET seen_at = now(), updated_at = now() WHERE id = $1 AND seen_at IS NULL`, id)
}

// Respond records the client's answer. Answering also proves they saw it.
func (s *ServiceNoticeStore) Respond(ctx context.Context, tx pgx.Tx, id uuid.UUID, response domain.ServiceNoticeResponse, days, note string) error {
	return s.exec(ctx, tx, "record service notice response",
		`UPDATE service_notices
		    SET response = $2, responded_at = now(), seen_at = COALESCE(seen_at, now()),
		        preferred_days = $3, response_note = $4, updated_at = now()
		  WHERE id = $1`, id, string(response), days, note)
}

// Reopen readies a notice to be sent again: the clock restarts and an earlier
// "not now" is cleared, because the client is being asked afresh. technicianID
// is who has the job now; the job key is replaced when that has changed, which
// closes the previous technician's link.
func (s *ServiceNoticeStore) Reopen(ctx context.Context, tx pgx.Tx, id uuid.UUID, technicianID *uuid.UUID) error {
	return s.exec(ctx, tx, "reopen service notice",
		`UPDATE service_notices
		    SET client_sent_at = NULL, send_failed_at = NULL, seen_at = NULL,
		        response = NULL, responded_at = NULL, preferred_days = '', response_note = '',
		        technician_sent_at = CASE WHEN technician_id IS DISTINCT FROM $2 THEN NULL ELSE technician_sent_at END,
		        job_key = CASE WHEN technician_id IS DISTINCT FROM $2 THEN gen_random_uuid() ELSE job_key END,
		        technician_id = $2, updated_at = now()
		  WHERE id = $1`, id, technicianID)
}
