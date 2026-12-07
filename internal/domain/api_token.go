package domain

import (
	"time"

	"github.com/google/uuid"
)

// APIToken is a staff member's personal access token for the JSON API, as
// everything above the store sees it. It has no secret field: the secret is
// shown once, when the token is made, and only its hash is stored.
type APIToken struct {
	ID      uuid.UUID
	StaffID uuid.UUID
	Name    string
	// Scopes are permission strings from platform/auth. A request made with
	// the token may do what the owner's role allows and the scopes name.
	Scopes     []string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastUsedAt *time.Time
	LastUsedIP *string
	RevokedAt  *time.Time
}

// Usable reports whether the token may still authenticate at now: not
// revoked and not expired. Whether its owner is still active is a question
// about the owner.
func (t APIToken) Usable(now time.Time) bool {
	return t.RevokedAt == nil && now.Before(t.ExpiresAt)
}
