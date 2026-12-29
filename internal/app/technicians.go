package app

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/store"
)

// TechnicianService owns the list of people who service machines: the crew,
// and outside technicians who have no login. Part of the equipment service
// module; see docs/equipment-service-module.md.
type TechnicianService struct {
	technicians *store.TechnicianStore
	audit       *audit.AuditWriter
}

// NewTechnicianService creates a new TechnicianService.
func NewTechnicianService(technicians *store.TechnicianStore, auditWriter *audit.AuditWriter) *TechnicianService {
	return &TechnicianService{technicians: technicians, audit: auditWriter}
}

// TechnicianParams is everything editable about a technician.
type TechnicianParams = store.TechnicianParams

func cleanTechnician(p TechnicianParams) (TechnicianParams, error) {
	p.Name = strings.TrimSpace(p.Name)
	p.Company = strings.TrimSpace(p.Company)
	p.Phone = strings.TrimSpace(p.Phone)
	p.Email = domain.NormalizeEmail(p.Email)
	if p.Name == "" {
		return p, ErrTechnicianNameRequired
	}
	// A bare address only. The value goes straight into a To: header, where
	// "Name <a@b>" or a comma-separated pair would mean something else.
	addr, err := mail.ParseAddress(p.Email)
	if err != nil || addr.Address != p.Email {
		return p, ErrTechnicianEmailInvalid
	}
	return p, nil
}

// Create adds a technician, active from the start.
func (s *TechnicianService) Create(ctx context.Context, tx pgx.Tx, p TechnicianParams, actor Actor) (*domain.Technician, error) {
	p, err := cleanTechnician(p)
	if err != nil {
		return nil, err
	}
	p.Active = true
	t, err := s.technicians.Create(ctx, tx, p)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrTechnicianEmailTaken
		}
		return nil, err
	}
	return t, s.record(ctx, tx, audit.AuditTechnicianCreated, t, actor)
}

// Update rewrites a technician. Deactivating one stops their mail and closes
// their job links; their machines keep naming them until reassigned.
func (s *TechnicianService) Update(ctx context.Context, tx pgx.Tx, id uuid.UUID, p TechnicianParams, actor Actor) (*domain.Technician, error) {
	p, err := cleanTechnician(p)
	if err != nil {
		return nil, err
	}
	t, err := s.technicians.Update(ctx, tx, id, p)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTechnicianNotFound
		}
		if isUniqueViolation(err) {
			return nil, ErrTechnicianEmailTaken
		}
		return nil, err
	}
	return t, s.record(ctx, tx, audit.AuditTechnicianUpdated, t, actor)
}

func (s *TechnicianService) record(ctx context.Context, tx pgx.Tx, action string, t *domain.Technician, actor Actor) error {
	if err := s.audit.Record(ctx, tx, audit.AuditEntry{
		ActorType:    actor.Type,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       action,
		ResourceType: "technician",
		ResourceID:   t.ID,
		Metadata: map[string]any{
			"name": t.Name, "company": t.Company, "email": t.Email,
			"active": t.Active, "outside": t.Outside(),
		},
	}); err != nil {
		return fmt.Errorf("audit technician: %w", err)
	}
	return nil
}

// GetByID returns one technician.
func (s *TechnicianService) GetByID(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.Technician, error) {
	t, err := s.technicians.GetByID(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTechnicianNotFound
	}
	return t, err
}

// List returns technicians, active ones first.
func (s *TechnicianService) List(ctx context.Context, tx pgx.Tx, activeOnly bool) ([]domain.Technician, error) {
	return s.technicians.List(ctx, tx, activeOnly)
}
