package audit

// Audit actions for staff API tokens. In their own file so the feature's
// actions are one listing. Neither entry's snapshot or metadata ever holds
// the token, its secret or the secret's hash.
const (
	AuditAPITokenCreated = "api_token.created"
	// AuditAPITokenRevoked records a token revoked from the token page, or by
	// deactivating its owner (metadata "reason": "owner_deactivated").
	AuditAPITokenRevoked = "api_token.revoked"
)
