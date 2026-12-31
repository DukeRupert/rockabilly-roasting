package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/domain"
)

// TechnicianStore persists the people who service machines. Part of the
// equipment service module; see docs/equipment-service-module.md.
type TechnicianStore struct{}

// NewTechnicianStore creates a new TechnicianStore.
func NewTechnicianStore() *TechnicianStore { return &TechnicianStore{} }

const technicianColumns = `id, name, company, email, phone, staff_id, active, created_at, updated_at`

func scanTechnician(row rowScanner) (*domain.Technician, error) {
	var t domain.Technician
	if err := row.Scan(&t.ID, &t.Name, &t.Company, &t.Email, &t.Phone, &t.StaffID,
		&t.Active, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, err
	}
	return &t, nil
}

// TechnicianParams is everything editable about a technician.
type TechnicianParams struct {
	Name    string
	Company string
	Email   string
	Phone   string
	StaffID *uuid.UUID
	Active  bool
}

// Create adds a technician.
func (s *TechnicianStore) Create(ctx context.Context, tx pgx.Tx, p TechnicianParams) (*domain.Technician, error) {
	t, err := scanTechnician(tx.QueryRow(ctx,
		`INSERT INTO technicians (name, company, email, phone, staff_id, active)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+technicianColumns,
		p.Name, p.Company, p.Email, p.Phone, p.StaffID, p.Active))
	if err != nil {
		return nil, fmt.Errorf("create technician: %w", err)
	}
	return t, nil
}

// Update rewrites a technician. Returns pgx.ErrNoRows when there is none.
func (s *TechnicianStore) Update(ctx context.Context, tx pgx.Tx, id uuid.UUID, p TechnicianParams) (*domain.Technician, error) {
	t, err := scanTechnician(tx.QueryRow(ctx,
		`UPDATE technicians
		    SET name = $2, company = $3, email = $4, phone = $5, staff_id = $6, active = $7,
		        updated_at = now()
		  WHERE id = $1 RETURNING `+technicianColumns,
		id, p.Name, p.Company, p.Email, p.Phone, p.StaffID, p.Active))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		return nil, fmt.Errorf("update technician %s: %w", id, err)
	}
	return t, nil
}

// GetByID returns one technician, or pgx.ErrNoRows.
func (s *TechnicianStore) GetByID(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.Technician, error) {
	t, err := scanTechnician(tx.QueryRow(ctx,
		`SELECT `+technicianColumns+` FROM technicians WHERE id = $1`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		return nil, fmt.Errorf("get technician %s: %w", id, err)
	}
	return t, nil
}

// List returns technicians by name, active ones first.
func (s *TechnicianStore) List(ctx context.Context, tx pgx.Tx, activeOnly bool) ([]domain.Technician, error) {
	query := `SELECT ` + technicianColumns + ` FROM technicians`
	if activeOnly {
		query += ` WHERE active`
	}
	rows, err := tx.Query(ctx, query+` ORDER BY active DESC, lower(name)`)
	if err != nil {
		return nil, fmt.Errorf("list technicians: %w", err)
	}
	defer rows.Close()

	var out []domain.Technician
	for rows.Next() {
		t, err := scanTechnician(rows)
		if err != nil {
			return nil, fmt.Errorf("scan technician: %w", err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list technicians: %w", err)
	}
	return out, nil
}
