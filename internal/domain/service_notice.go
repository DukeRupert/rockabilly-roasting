package domain

import (
	"time"

	"github.com/google/uuid"
)

// Technicians and maintenance notices: who does the work, and what the client
// said when they were told it was due. Part of the equipment service module;
// see docs/equipment-service-module.md.

// Technician is somebody who services machines. StaffID is set when they can
// also sign in; an outside technician has none and works from emailed links.
type Technician struct {
	ID        uuid.UUID
	Name      string
	Company   string
	Email     string
	Phone     string
	StaffID   *uuid.UUID
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Outside reports whether this technician works somewhere else.
func (t Technician) Outside() bool { return t.StaffID == nil }

// Label is the technician in one line, for a picker.
func (t Technician) Label() string {
	if t.Company == "" {
		return t.Name
	}
	return t.Name + " (" + t.Company + ")"
}

// ServiceNoticeResponse is a client's answer to a notice. Empty until they give
// one.
type ServiceNoticeResponse string

const (
	ServiceNoticeAccepted ServiceNoticeResponse = "accepted"
	ServiceNoticeDeclined ServiceNoticeResponse = "declined"
)

// Valid reports whether r is an answer.
func (r ServiceNoticeResponse) Valid() bool {
	return r == ServiceNoticeAccepted || r == ServiceNoticeDeclined
}

// ServiceNoticeSilentAfter is how long a client gets to answer before the job
// needs a phone call.
const ServiceNoticeSilentAfter = 5 * 24 * time.Hour

// ServiceNotice is one message to one client about the work due at one site.
type ServiceNotice struct {
	ID               uuid.UUID
	CustomerID       uuid.UUID
	AddressID        *uuid.UUID
	TechnicianID     *uuid.UUID
	JobKey           uuid.UUID
	ClientSentAt     *time.Time
	TechnicianSentAt *time.Time
	SendFailedAt     *time.Time
	SendCount        int
	SeenAt           *time.Time
	Response         ServiceNoticeResponse
	RespondedAt      *time.Time
	PreferredDays    string
	ResponseNote     string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ServiceNoticeState is where a notice has got to, in the words staff see.
type ServiceNoticeState string

const (
	ServiceNoticeStateNotSent  ServiceNoticeState = "not_sent"
	ServiceNoticeStateSent     ServiceNoticeState = "sent"
	ServiceNoticeStateSeen     ServiceNoticeState = "seen"
	ServiceNoticeStateAccepted ServiceNoticeState = "accepted"
	ServiceNoticeStateDeclined ServiceNoticeState = "declined"
	ServiceNoticeStateFailed   ServiceNoticeState = "failed"
)

// Label is the state in words.
func (s ServiceNoticeState) Label() string {
	switch s {
	case ServiceNoticeStateSent:
		return "Sent"
	case ServiceNoticeStateSeen:
		return "Seen"
	case ServiceNoticeStateAccepted:
		return "Accepted"
	case ServiceNoticeStateDeclined:
		return "Declined"
	case ServiceNoticeStateFailed:
		return "Send failed"
	}
	return "Not sent"
}

// State is the furthest the notice has got. An answer outranks everything: a
// client who said yes from the banner has answered, whatever their email did.
func (n *ServiceNotice) State() ServiceNoticeState {
	switch {
	case n == nil:
		return ServiceNoticeStateNotSent
	case n.Response == ServiceNoticeAccepted:
		return ServiceNoticeStateAccepted
	case n.Response == ServiceNoticeDeclined:
		return ServiceNoticeStateDeclined
	case n.SeenAt != nil:
		return ServiceNoticeStateSeen
	case n.SendFailedAt != nil:
		return ServiceNoticeStateFailed
	case n.ClientSentAt != nil:
		return ServiceNoticeStateSent
	}
	return ServiceNoticeStateNotSent
}

// StateAt is when the notice reached its current state, nil before it was sent.
func (n *ServiceNotice) StateAt() *time.Time {
	switch n.State() {
	case ServiceNoticeStateAccepted, ServiceNoticeStateDeclined:
		return n.RespondedAt
	case ServiceNoticeStateSeen:
		return n.SeenAt
	case ServiceNoticeStateFailed:
		return n.SendFailedAt
	case ServiceNoticeStateSent:
		return n.ClientSentAt
	}
	return nil
}

// NeedsCall reports whether email has done what it can: the client said no, the
// mail could not be sent, or nobody has answered in ServiceNoticeSilentAfter.
//
// store.MaintenanceScopeNeedsCall is the same rule in SQL. Move one and you
// must move the other.
func (n *ServiceNotice) NeedsCall(now time.Time) bool {
	switch n.State() {
	case ServiceNoticeStateDeclined, ServiceNoticeStateFailed:
		return true
	case ServiceNoticeStateSent, ServiceNoticeStateSeen:
		return n.ClientSentAt != nil && n.ClientSentAt.Before(now.Add(-ServiceNoticeSilentAfter))
	}
	return false
}

// EquipmentMakeSummary is one manufacturer's machines in the field, for the
// page that shows a manufacturer how its equipment is being looked after.
type EquipmentMakeSummary struct {
	Make     string
	Machines int
	// UnderWarranty counts machines whose recorded warranty has not run out.
	UnderWarranty int
	// OnPlan counts machines with a live maintenance plan.
	OnPlan int
	// Overdue counts machines with at least one job past its date.
	Overdue int
	// WarrantyAtRisk counts machines still under warranty with a
	// warranty-required job past its date.
	WarrantyAtRisk int
}

// OnSchedule is machines on a plan with nothing overdue.
func (s EquipmentMakeSummary) OnSchedule() int { return s.OnPlan - s.Overdue }

// NoPlan is machines nobody has scheduled maintenance for.
func (s EquipmentMakeSummary) NoPlan() int { return s.Machines - s.OnPlan }
