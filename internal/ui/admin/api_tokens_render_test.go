package admin

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

func renderAPITokens(t *testing.T, p APITokensProps) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, APITokensContent(p).Render(context.Background(), &buf))
	return buf.String()
}

func tokenPageProps() APITokensProps {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	me := uuid.New()
	agent := uuid.New()
	revoked := now.Add(-time.Hour)
	return APITokensProps{
		Nav: SettingsNav{StaffRole: string(domain.StaffRoleAdmin)},
		Owners: []APITokenOwner{
			{ID: me, Name: "Logan", Role: domain.StaffRoleAdmin, IsSelf: true, Scopes: []string{"orders:view", "system:write"}},
			{ID: agent, Name: "Shop Agent", Role: domain.StaffRoleAgent, Scopes: []string{"invoices:view", "orders:view"}},
		},
		Tokens: []APITokenRow{
			{OwnerName: "Shop Agent", Token: domain.APIToken{ID: uuid.New(), StaffID: agent, Name: "shop pc", Scopes: []string{"orders:view"}, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}},
			{OwnerName: "Logan", Token: domain.APIToken{ID: uuid.New(), StaffID: me, Name: "old laptop", Scopes: []string{"orders:view"}, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour), RevokedAt: &revoked}},
		},
		Now: now,
	}
}

// A form per account, each posting its owner, and the agent's scopes are
// ticked to start: its role is already exactly what it needs.
func TestAPITokensPage_AFormPerOwner(t *testing.T) {
	p := tokenPageProps()
	html := renderAPITokens(t, p)

	assert.Contains(t, html, "A token for you")
	assert.Contains(t, html, "A token for Shop Agent")
	for _, o := range p.Owners {
		assert.Contains(t, html, `name="owner_id" value="`+o.ID.String()+`"`)
	}
	assert.Contains(t, html, `value="invoices:view" checked`)
	assert.NotContains(t, html, `value="system:write" checked`, "a person's own scopes start unticked")
}

// The token is shown on the page that made it and nowhere else.
func TestAPITokensPage_ShowsTheNewTokenOnce(t *testing.T) {
	p := tokenPageProps()
	assert.NotContains(t, renderAPITokens(t, p), "hiri_pat_")

	minted := "hiri_pat_0123456789abcdef0123456789abcdef_example"
	p.NewToken = minted
	p.NewTokenOwner = "Shop Agent"
	html := renderAPITokens(t, p)
	assert.Contains(t, html, p.NewToken)
	assert.Contains(t, html, "Copy the new token for Shop Agent now")
}

// The page that shows a token keeps htmx from saving it to the history cache
// in localStorage; pages that show no token are cached as usual.
func TestAPITokensPage_NewTokenStaysOutOfHistory(t *testing.T) {
	p := tokenPageProps()
	assert.NotContains(t, renderAPITokens(t, p), `hx-history="false"`)

	minted := "hiri_pat_0123456789abcdef0123456789abcdef_example"
	p.NewToken, p.NewTokenOwner = minted, "Shop Agent"
	assert.Contains(t, renderAPITokens(t, p), `hx-history="false"`)
}

// Only an active token offers Revoke, behind the confirm dialog.
func TestAPITokensPage_RevokeOnlyActive(t *testing.T) {
	p := tokenPageProps()
	html := renderAPITokens(t, p)
	assert.Equal(t, 1, strings.Count(html, "/revoke"))
	assert.Contains(t, html, "/admin/settings/api-tokens/"+p.Tokens[0].Token.ID.String()+"/revoke")
	assert.Contains(t, html, "data-confirm")
	assert.Contains(t, html, "Revoked")
}
