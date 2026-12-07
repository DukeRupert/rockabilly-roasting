package admin

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

func renderSettings(t *testing.T, props SettingsProps) string {
	t.Helper()
	if props.MerchantTZ == nil {
		props.MerchantTZ = time.UTC
	}
	var buf bytes.Buffer
	require.NoError(t, SettingsContent(props).Render(context.Background(), &buf))
	return buf.String()
}

// healthyShipping is a fully configured shop — the baseline the issue rules are
// measured against, so a new rule that fires on a correct setup fails here.
func healthyShipping() ShippingSettings {
	return ShippingSettings{
		FlatRateCents:           600,
		LocalDeliveryEnabled:    true,
		LocalDeliveryWeekdays:   []time.Weekday{time.Monday, time.Thursday},
		LocalDeliveryCutoff:     "09:00",
		LocalPickupEnabled:      true,
		LocalPickupInstructions: "101 W Kennewick Ave, Tue–Sat 8a–4p",
		OriginName:              "Rockabilly Roasting Co.",
		OriginStreet1:           "101 W Kennewick Ave",
		OriginCity:              "Kennewick",
		OriginState:             "WA",
		OriginZip:               "99336",
		OriginCountry:           "US",
		OriginEmail:             "shop@example.com",
		OriginPhone:             "5094920668",
	}
}

// Nothing wrong must produce nothing to read. An "all clear" panel on every
// settings page is a thing staff learn to skip, which is exactly the habit that
// makes the real warnings invisible.
func TestSettingsIssues_SilentWhenHealthy(t *testing.T) {
	qb := QBConnectionStatus{Connected: true, RefreshExpiresAt: ptrTime(time.Now().Add(90 * 24 * time.Hour))}
	assert.Empty(t, SettingsIssuesFor(healthyShipping(), qb, true, 3))

	html := renderSettings(t, SettingsProps{Shipping: healthyShipping()})
	assert.NotContains(t, html, "Needs attention")
}

// The origin email and phone are not decoration: USPS rejects the label buy
// without them, and the failure surfaces in Fulfillment with nothing pointing
// back here.
func TestSettingsIssues_OriginContactBreaksLabels(t *testing.T) {
	s := healthyShipping()
	s.OriginPhone = ""

	issues := SettingsIssuesFor(s, QBConnectionStatus{}, false, 1)
	require.Len(t, issues, 1)
	assert.True(t, issues[0].Broken)
	assert.Equal(t, settingsTabShipping, issues[0].Tab)
	assert.Equal(t, "/admin/settings#origin", issues[0].href())
}

// A pickup offer with no instructions sends a "come and get it" email that
// names no address.
func TestSettingsIssues_PickupWithoutInstructions(t *testing.T) {
	s := healthyShipping()
	s.LocalPickupInstructions = ""

	issues := SettingsIssuesFor(s, QBConnectionStatus{}, false, 1)
	require.Len(t, issues, 1)
	assert.Contains(t, issues[0].Title, "Pickup is offered")
}

// Delivery days drive a real date at checkout. On with none is an offer the
// shop cannot keep.
func TestSettingsIssues_DeliveryOnWithNoDays(t *testing.T) {
	s := healthyShipping()
	s.LocalDeliveryWeekdays = nil

	issues := SettingsIssuesFor(s, QBConnectionStatus{}, false, 1)
	require.Len(t, issues, 1)
	assert.True(t, issues[0].Broken)
	assert.Equal(t, "/admin/settings#local-fulfillment", issues[0].href())
}

// QuickBooks tokens expire on a clock nobody watches and the failure is silent.
// Fourteen days out is a warning; a week out it is treated as already broken,
// because reconnecting needs a person with QuickBooks credentials to be free.
func TestSettingsIssues_QuickBooksExpiryEscalates(t *testing.T) {
	s := healthyShipping()

	far := SettingsIssuesFor(s, QBConnectionStatus{Connected: true, RefreshExpiresAt: ptrTime(time.Now().Add(40 * 24 * time.Hour))}, true, 1)
	assert.Empty(t, far)

	soon := SettingsIssuesFor(s, QBConnectionStatus{Connected: true, RefreshExpiresAt: ptrTime(time.Now().Add(12*24*time.Hour + time.Hour))}, true, 1)
	require.Len(t, soon, 1)
	assert.False(t, soon[0].Broken)
	assert.Equal(t, settingsTabIntegrations, soon[0].Tab)

	urgent := SettingsIssuesFor(s, QBConnectionStatus{Connected: true, RefreshExpiresAt: ptrTime(time.Now().Add(5*24*time.Hour + time.Hour))}, true, 1)
	require.Len(t, urgent, 1)
	assert.True(t, urgent[0].Broken)

	// With QuickBooks not configured at all there is nothing to warn about.
	assert.Empty(t, SettingsIssuesFor(s, QBConnectionStatus{}, false, 1))
}

// Past the expiry the raw countdown goes negative. "-3 days" reads as a
// rendering bug at the exact moment the page is describing an outage, so both
// the attention row and the card say the outage instead.
func TestSettingsIssues_QuickBooksAlreadyExpired(t *testing.T) {
	expired := ptrTime(time.Now().Add(-3 * 24 * time.Hour))

	issues := SettingsIssuesFor(healthyShipping(), QBConnectionStatus{Connected: true, RefreshExpiresAt: expired}, true, 1)
	require.Len(t, issues, 1)
	assert.Equal(t, "QuickBooks access has expired", issues[0].Title)
	assert.True(t, issues[0].Broken)

	assert.Equal(t, "Expired", refreshTokenRemainingLabel(expired))
	assert.Equal(t, "Expires today", refreshTokenRemainingLabel(ptrTime(time.Now().Add(6*time.Hour))))
	assert.Equal(t, "1 day", refreshTokenRemainingLabel(ptrTime(time.Now().Add(25*time.Hour))))
}

// A status read that failed is a different fact from a disconnection, and only
// one of them is worth sending someone to Intuit over.
func TestSettingsIssues_UnreadableQuickBooksStatusIsNotADisconnection(t *testing.T) {
	unavailable := QBConnectionStatus{Unavailable: true}
	assert.Empty(t, SettingsIssuesFor(healthyShipping(), unavailable, true, 1))

	// A genuine disconnection still warns.
	issues := SettingsIssuesFor(healthyShipping(), QBConnectionStatus{}, true, 1)
	require.Len(t, issues, 1)
	assert.Equal(t, "QuickBooks is not connected", issues[0].Title)

	html := renderIntegrations(t, SettingsIntegrationsProps{QB: unavailable, QBEnabled: true})
	assert.Contains(t, html, "Status unknown")
	assert.NotContains(t, html, "Not connected")
	// Not knowing the status is exactly when someone may need to reconnect, so
	// the way out has to stay on the page — but not the destructive one.
	require.NotEmpty(t, anchorsTo(html, "/admin/settings/integrations/quickbooks/connect"))
	// Asserted on the route rather than the label: the word appears in prose on
	// this card, and it is the destructive *action* that must be absent.
	assert.NotContains(t, html, "quickbooks/disconnect")
}

// The OAuth handoff 302s to intuit.com. A boosted link fetches that by XHR,
// where a cross-origin redirect cannot become a navigation, so both entry
// points have to opt out of hx-boost.
func TestSettingsIntegrations_OAuthLinksAreNotBoosted(t *testing.T) {
	// Asserted per-anchor rather than as one attribute-ordered string: the point
	// is that every link to the connect route opts out, whatever order its
	// attributes end up in.
	// Every state that offers the connect route, not just the two obvious ones:
	// the unavailable card offers it too, and a guard that misses an entry point
	// is a guard that will not notice the one that regresses.
	for name, html := range map[string]string{
		"reconnect": renderIntegrations(t, SettingsIntegrationsProps{
			QB:        QBConnectionStatus{Connected: true},
			QBEnabled: true,
		}),
		"connect": renderIntegrations(t, SettingsIntegrationsProps{QBEnabled: true}),
		"unavailable": renderIntegrations(t, SettingsIntegrationsProps{
			QB:        QBConnectionStatus{Unavailable: true},
			QBEnabled: true,
		}),
	} {
		anchors := anchorsTo(html, "/admin/settings/integrations/quickbooks/connect")
		require.NotEmpty(t, anchors, "%s state should offer a link to the connect route", name)
		for _, anchor := range anchors {
			assert.Contains(t, anchor, `hx-boost="false"`, "%s link must not be boosted: %s", name, anchor)
		}
	}
}

// Broken settings sort ahead of warnings: the list is read from the top and
// attention runs out before the scrollbar does.
func TestSettingsIssues_BrokenFirst(t *testing.T) {
	s := healthyShipping()
	s.OriginEmail = "" // broken

	issues := SettingsIssuesFor(s, QBConnectionStatus{}, true, 1) // QB unconnected = warning
	require.Len(t, issues, 2)
	assert.True(t, issues[0].Broken)
	assert.False(t, issues[1].Broken)
}

// The count belongs on the tab that owns the fix, and only the staff who can
// reach the team roster get its tab.
func TestSettingsNav_TabCountsAndTeamVisibility(t *testing.T) {
	nav := SettingsNav{
		StaffRole: string(domain.StaffRoleAdmin),
		Issues: []SettingsIssue{
			{Tab: settingsTabShipping, Broken: true},
			{Tab: settingsTabShipping},
			{Tab: settingsTabIntegrations},
		},
	}
	tabs := nav.tabs()
	require.Len(t, tabs, 7)
	assert.Equal(t, 2, tabs[0].Count)
	assert.Equal(t, 0, tabs[1].Count)
	assert.Equal(t, 1, tabs[3].Count)
	assert.Equal(t, settingsTabModules, tabs[4].Href)
	// Team and API tokens come last, after Modules — they are the tabs that
	// disappear for staff who cannot manage the roster or the system, so they
	// are the only indexes that move.
	assert.Equal(t, settingsTabTeam, tabs[5].Href)
	assert.Equal(t, settingsTabAPITokens, tabs[6].Href)

	support := SettingsNav{StaffRole: string(domain.StaffRoleSupport)}
	for _, tab := range support.tabs() {
		assert.NotEqual(t, settingsTabTeam, tab.Href)
		assert.NotEqual(t, settingsTabAPITokens, tab.Href)
	}
}

// A problem on another tab still has to reach the staffer standing here — that
// is the whole reason the strip renders on every page in the section.
func TestSettings_AttentionListSurfacesOtherTabsProblems(t *testing.T) {
	html := renderSettings(t, SettingsProps{
		Shipping: healthyShipping(),
		Nav: SettingsNav{
			StaffRole: string(domain.StaffRoleAdmin),
			Issues: []SettingsIssue{
				{Tab: settingsTabIntegrations, Title: "QuickBooks access expires in 3 days", Detail: "Reconnect before it lapses.", Broken: true},
			},
		},
	})

	assert.Contains(t, html, "Needs attention")
	assert.Contains(t, html, "QuickBooks access expires in 3 days")
	assert.Contains(t, html, "/admin/settings/integrations")
	// Broken issues carry the same rust flag the order lists use for stuck work.
	assert.Contains(t, html, "row-link-stale")
}

// A rejected save must not throw away the twenty fields that were fine. The
// form comes back with what was typed, the bad field marked, and a message that
// does not look like success.
func TestSettings_RejectedSaveKeepsInputAndMarksField(t *testing.T) {
	s := healthyShipping()
	s.Draft = true
	s.FlatRateInput = "six dollars"
	s.ThresholdInput = "45"
	s.TareInput = "2.50"

	html := renderSettings(t, SettingsProps{
		Shipping:    s,
		FieldErrors: map[string]string{"flat_rate": "Enter a dollar amount, e.g. 6.00."},
		Flash:       Flash{Message: "Nothing was saved — check the fields marked below.", Error: true},
	})

	assert.Contains(t, html, `value="six dollars"`)
	assert.Contains(t, html, `value="45"`)
	assert.Contains(t, html, "Enter a dollar amount, e.g. 6.00.")
	assert.Contains(t, html, "border-rr-red")
	// An error must not arrive in the success panel, and it interrupts a screen
	// reader where a success does not.
	assert.Contains(t, html, "badge-red")
	assert.Contains(t, html, `role="alert"`)
	assert.NotContains(t, html, "badge-green")
}

// The two rate fields only mean something together. The echo is what catches a
// threshold typed in cents before a customer meets it.
func TestShippingRuleSummary(t *testing.T) {
	s := ShippingSettings{FlatRateCents: 600}
	assert.Equal(t, "Every non-local order pays $6.00 shipping — no free-shipping threshold is set.", shippingRuleSummary(s))

	threshold := 4500
	s.FreeShippingThreshold = &threshold
	s.LocalZipCodes = []string{"99336", "99337"}
	assert.Equal(t,
		"Orders under $45.00 pay $6.00 shipping; $45.00 and over ship free. Orders to the 2 local zips ship free either way.",
		shippingRuleSummary(s))
}

// A rejected save re-renders in place instead of redirecting, and hx-boost
// pushes the form's action into history — so that action is the URL the staffer
// is left on and the one a refresh will GET. It has to be the Shipping tab's own
// URL, which has a GET route; a POST-only verb path would answer that refresh
// with a 405 on the page they were just told to go fix.
func TestSettings_FormPostsToATabURLThatAnswersGET(t *testing.T) {
	html := renderSettings(t, SettingsProps{Shipping: healthyShipping()})

	assert.Contains(t, html, `action="`+settingsTabShipping+`"`)
	assert.NotContains(t, html, `action="`+settingsTabShipping+`/shipping"`)
}

// "Customers currently see" has to describe what a customer actually meets.
// On a rejected save the form fields hold the draft, but nothing has reached
// disk — so the echo reads from the saved config. Rendering the draft there
// meant a mistyped rate announced "$0.00 shipping" directly under a banner
// saying nothing had been saved: the page contradicted itself at the one
// moment the staffer was reading it closely.
func TestSettings_EchoShowsSavedRuleNotRejectedDraft(t *testing.T) {
	saved := healthyShipping() // $6.00 flat rate, in force

	// The staffer fluffs the rate; parsing leaves it at zero in the draft.
	draft := healthyShipping()
	draft.Draft = true
	draft.FlatRateCents = 0
	draft.FlatRateInput = "6..00"

	html := renderSettings(t, SettingsProps{
		Shipping:    draft,
		Saved:       saved,
		FieldErrors: map[string]string{"flat_rate": "Enter a dollar amount, e.g. 6.00."},
		Flash:       Flash{Message: "Nothing was saved — check the fields marked below.", Error: true},
	})

	// The echo states the rule still in force...
	assert.Contains(t, html, "Every non-local order pays $6.00 shipping")
	assert.NotContains(t, html, "pays $0.00 shipping")
	// ...while the field still hands back exactly what was typed.
	assert.Contains(t, html, `value="6..00"`)
}

// Clearing a number is an edit, not an absence. The threshold is how free
// shipping gets switched off and the tare is optional, so emptying either is a
// thing a staffer means to do — and if validation then trips on some other
// field, the cleared box has to come back cleared. It used to come back holding
// the old number, because the helpers inferred "no draft" from an empty input
// string and could not tell a cleared field from an unsubmitted one. The form
// would then argue with an edit the staffer had just made, and saving again
// would quietly restore the value they had removed.
func TestSettings_RejectedSaveKeepsClearedFieldsCleared(t *testing.T) {
	stored := 4500
	s := healthyShipping()
	s.FreeShippingThreshold = &stored // $45.00 currently in force
	s.TareWeightOz = 2.5

	// The staffer clears both, then trips validation on the flat rate.
	s.Draft = true
	s.FlatRateInput = "six dollars"
	s.ThresholdInput = ""
	s.TareInput = ""

	html := renderSettings(t, SettingsProps{
		Shipping:    s,
		Saved:       healthyShipping(),
		FieldErrors: map[string]string{"flat_rate": "Enter a dollar amount, e.g. 6.00."},
		Flash:       Flash{Message: "Nothing was saved — check the fields marked below.", Error: true},
	})

	// Both cleared boxes come back empty rather than repopulated.
	assert.NotContains(t, html, `value="45.00"`)
	assert.NotContains(t, html, `value="2.50"`)
	assert.Contains(t, html, `name="free_threshold"`)
	// The field that actually failed still shows what was typed.
	assert.Contains(t, html, `value="six dollars"`)
}

// The flag is what separates a draft from a fresh load: with it unset the form
// renders the stored config, so an ordinary GET is never at the mercy of a
// stale input string.
func TestShippingSettings_NonDraftRendersStoredValues(t *testing.T) {
	stored := 4500
	s := healthyShipping()
	s.FreeShippingThreshold = &stored
	s.TareWeightOz = 2.5
	s.FlatRateInput = "ignored" // set, but Draft is false

	assert.Equal(t, "6.00", s.flatRateValue())
	assert.Equal(t, "45.00", s.thresholdValue())
	assert.Equal(t, "2.50", s.tareValue())
}

func renderIntegrations(t *testing.T, props SettingsIntegrationsProps) string {
	t.Helper()
	if props.MerchantTZ == nil {
		props.MerchantTZ = time.UTC
	}
	var buf bytes.Buffer
	require.NoError(t, SettingsIntegrationsContent(props).Render(context.Background(), &buf))
	return buf.String()
}

// anchorsTo returns every <a> tag in html whose href is exactly the given path.
func anchorsTo(html, href string) []string {
	var out []string
	for _, chunk := range strings.Split(html, "<a ")[1:] {
		tag := "<a " + chunk[:strings.Index(chunk, ">")+1]
		if strings.Contains(tag, `href="`+href+`"`) {
			out = append(out, tag)
		}
	}
	return out
}

func ptrTime(t time.Time) *time.Time { return &t }

// --- Moved delivery runs ---

// renderPostponements renders the settings page the way production does: the
// panel reads the saved schedule, so the helper sets both halves rather than
// letting a test accidentally prove the draft path.
func renderPostponements(t *testing.T, saved ShippingSettings, rows []PostponementRow) string {
	t.Helper()
	return renderSettings(t, SettingsProps{Shipping: saved, Saved: saved, Postponements: rows})
}

// The panel only exists to amend a schedule, so it must not appear when there
// is no schedule to amend. A shop that has not set up local delivery would
// otherwise be offered a form whose every submission the service refuses.
func TestPostponementsPanel_HiddenWithoutSchedule(t *testing.T) {
	noDelivery := healthyShipping()
	noDelivery.LocalDeliveryEnabled = false
	assert.NotContains(t, renderPostponements(t, noDelivery, nil), "Moved delivery runs")

	noDays := healthyShipping()
	noDays.LocalDeliveryWeekdays = nil
	assert.NotContains(t, renderPostponements(t, noDays, nil), "Moved delivery runs")

	// With a schedule, it is there.
	assert.Contains(t, renderPostponements(t, healthyShipping(), nil), "Moved delivery runs")
}

// The panel's visibility follows the *saved* schedule, not the draft. A rejected
// save re-renders with what was typed, so gating on the draft meant unticking
// local delivery alongside a mistyped rate made the whole panel disappear —
// while the postponements sat untouched on disk, invisible and unmanageable
// until the staffer got the rest of the form right.
func TestPostponementsPanel_FollowsSavedNotDraft(t *testing.T) {
	draft := healthyShipping()
	draft.LocalDeliveryEnabled = false // what the staffer just typed, and got rejected

	html := renderSettings(t, SettingsProps{
		Shipping:      draft,
		Saved:         healthyShipping(),
		Postponements: []PostponementRow{{OriginalValue: "2026-09-07", OriginalLabel: "Monday, September 7", MovedToLabel: "Tuesday, September 8", Restorable: true}},
	})
	assert.Contains(t, html, "Moved delivery runs", "a rejected draft must not hide runs that are still on disk")
	assert.Contains(t, html, "Monday, September 7")
}

// An empty panel has to say so. Rendering just the add form would read as
// "nothing loaded" rather than "nothing moved", and the difference matters to a
// staffer checking whether somebody already handled a holiday.
func TestPostponementsPanel_EmptyState(t *testing.T) {
	assert.Contains(t, renderPostponements(t, healthyShipping(), nil), "No runs have been moved.")
}

// A recorded postponement renders both dates, its note, and a Restore control
// carrying the date the handler needs back.
func TestPostponementsPanel_RendersRows(t *testing.T) {
	html := renderPostponements(t, healthyShipping(), []PostponementRow{{
		OriginalValue: "2026-09-07",
		OriginalLabel: "Monday, September 7",
		MovedToLabel:  "Tuesday, September 8",
		Note:          "Labor Day",
		Restorable:    true,
	}})

	assert.Contains(t, html, "Monday, September 7")
	assert.Contains(t, html, "Tuesday, September 8")
	assert.Contains(t, html, "Labor Day")
	assert.NotContains(t, html, "No runs have been moved.")

	// The Restore form has to post the date back, or the handler cannot tell
	// which run to put back.
	assert.Contains(t, html, `name="original_date"`)
	assert.Contains(t, html, `value="2026-09-07"`)
	assert.Contains(t, html, "/admin/settings/delivery-postponements/delete")
}

// A run that has already been and gone is kept on the page and labelled, rather
// than hidden — a staffer looking back at a holiday should be able to see it
// was handled. But it gets no Restore button: putting a past run back would
// rewrite the promised date on orders delivered days ago, moving them onto the
// closed day the shop postponed away from.
func TestPostponementsPanel_MarksPastRunsAndWithholdsRestore(t *testing.T) {
	html := renderPostponements(t, healthyShipping(), []PostponementRow{{
		OriginalValue: "2026-01-01",
		OriginalLabel: "Thursday, January 1",
		MovedToLabel:  "Friday, January 2",
		StatusNote:    "Already run — kept for the record.",
		Restorable:    false,
	}})
	assert.Contains(t, html, "Already run")
	assert.Contains(t, html, "Thursday, January 1", "the record itself stays visible")
	assert.NotContains(t, html, "/admin/settings/delivery-postponements/delete",
		"a run that cannot be restored must not offer the button")
}

// Restoring re-dates customer orders, so it asks first — the convention every
// other destructive admin action follows.
func TestPostponementsPanel_RestoreConfirms(t *testing.T) {
	html := renderPostponements(t, healthyShipping(), []PostponementRow{{
		OriginalValue: "2026-09-07",
		OriginalLabel: "Monday, September 7",
		MovedToLabel:  "Tuesday, September 8",
		Restorable:    true,
	}})
	assert.Contains(t, html, "/admin/settings/delivery-postponements/delete")
	assert.Contains(t, html, "Put this run back on its scheduled day?")
}

// The add form posts to its own endpoint, not to the shipping form's. Sharing
// the shipping POST would mean a mistyped flat rate discards a holiday somebody
// just marked, which is the whole reason this is a separate form.
func TestPostponementsPanel_HasItsOwnForm(t *testing.T) {
	html := renderPostponements(t, healthyShipping(), nil)
	assert.Contains(t, html, `action="/admin/settings/delivery-postponements"`)
	assert.Contains(t, html, `name="moved_to_date"`)
	assert.Contains(t, html, `name="note"`)

	// Both date inputs are required — a blank one would post an unparseable
	// date and bounce back with an error the staffer could have been spared.
	postponeForm := html[strings.Index(html, "Moved delivery runs"):]
	assert.GreaterOrEqual(t, strings.Count(postponeForm, `type="date"`), 2)
}

// A run whose scheduled day has passed but which has not gone out yet — a
// Monday moved to Thursday, viewed on the Wednesday — is the ordinary middle
// state, and the one a two-flag model had no word for. It must say why it
// carries no button rather than silently dropping it.
func TestPostponementsPanel_ExplainsWhyRestoreIsMissing(t *testing.T) {
	html := renderPostponements(t, healthyShipping(), []PostponementRow{{
		OriginalValue: "2026-09-07",
		OriginalLabel: "Monday, September 7",
		MovedToLabel:  "Thursday, September 10",
		StatusNote:    "Its scheduled day has passed; the run still goes out Thursday, September 10.",
		Restorable:    false,
	}})
	assert.Contains(t, html, "Its scheduled day has passed")
	assert.NotContains(t, html, "/admin/settings/delivery-postponements/delete")
	assert.NotContains(t, html, "Already run", "it has not run yet")
}

// The app-credentials panel is the one place in the admin where a client
// secret is typed, so what it does NOT render matters as much as what it does.
func TestQBAppPanel_NeverRendersASecretBack(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{
		QBEnabled: true,
		QBApp: QBAppPanel{
			Configured:       true,
			HasStoredSecrets: true,
			ClientID:         "ABxxClientId",
			Environment:      domain.QBEnvironmentProduction,
			RedirectURI:      "https://shop.example.com/admin/settings/integrations/quickbooks/callback",
		},
	})

	assert.Contains(t, html, "ABxxClientId", "the client ID is not a secret and identifies the app")
	assert.Contains(t, html, `name="qb_client_secret"`)
	assert.Contains(t, html, `name="qb_webhook_verifier"`)
	// Neither secret input may carry a value attribute — a stored secret is
	// reported as stored, never echoed.
	for _, field := range []string{"qb_client_secret", "qb_webhook_verifier"} {
		input := inputNamed(t, html, field)
		assert.Contains(t, input, `type="password"`, "%s must be a password field", field)
		assert.NotContains(t, input, "value=", "%s must not echo a stored secret", field)
	}
	assert.Contains(t, html, "Stored. Leave blank to keep it.")
}

// A live connection was issued by the configured app, so the form is withheld
// rather than rendered and refused on submit.
func TestQBAppPanel_LockedWhileConnected(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{
		QB:        QBConnectionStatus{Connected: true},
		QBEnabled: true,
		QBApp: QBAppPanel{
			Configured: true,
			Connected:  true,
			ClientID:   "ABxxClientId",
		},
	})

	assert.NotContains(t, html, `name="qb_client_secret"`)
	assert.Contains(t, html, "Disconnect QuickBooks before changing these")
}

// An unreadable configuration is not an empty one. Offering the form here
// would invite a staffer to re-enter credentials that would not fix it — the
// encryption key is what changed.
func TestQBAppPanel_UnreadableSaysSoInsteadOfOfferingAForm(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{
		QBApp: QBAppPanel{Unreadable: true},
	})

	assert.NotContains(t, html, `name="qb_client_secret"`)
	assert.Contains(t, html, "encryption key changed")
}

// The redirect URI is derived from BASE_URL and has to be registered with
// Intuit character for character, so the page has to print it.
func TestQBAppPanel_ShowsTheRedirectURIToRegister(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{
		QBApp: QBAppPanel{RedirectURI: "https://shop.example.com/admin/settings/integrations/quickbooks/callback"},
	})

	assert.Contains(t, html, "https://shop.example.com/admin/settings/integrations/quickbooks/callback")
}

// inputNamed returns the single <input> tag carrying name="<field>".
func inputNamed(t *testing.T, html, field string) string {
	t.Helper()
	needle := `name="` + field + `"`
	at := strings.Index(html, needle)
	require.NotEqual(t, -1, at, "no input named %s", field)
	start := strings.LastIndex(html[:at], "<input")
	require.NotEqual(t, -1, start, "malformed input for %s", field)
	end := strings.Index(html[start:], ">")
	require.NotEqual(t, -1, end, "unterminated input for %s", field)
	return html[start : start+end+1]
}

// A rejected save must hand the form back with what was typed. The secrets
// cannot be re-rendered, so losing the client ID alongside them would cost the
// staffer every field on the form for one mistake.
func TestQBAppPanel_RejectedSaveKeepsInputAndMarksFields(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{
		QBApp: QBAppPanel{
			Draft: &QBAppDraft{
				ClientID:    "ABpastedClientId",
				Environment: domain.QBEnvironmentProduction,
			},
		},
		FieldErrors: map[string]string{
			"qb_client_secret":    "Enter the client secret.",
			"qb_webhook_verifier": "Enter the webhook verifier token.",
		},
	})

	assert.Contains(t, inputNamed(t, html, "qb_client_id"), `value="ABpastedClientId"`)
	assert.Contains(t, html, "Enter the client secret.")
	assert.Contains(t, html, "Enter the webhook verifier token.")
	// Marked, not merely described: the border changes so the eye lands on the
	// field before the sentence does.
	assert.Contains(t, inputNamed(t, html, "qb_client_secret"), "border-rr-red")
	assert.Contains(t, inputNamed(t, html, "qb_webhook_verifier"), "border-rr-red")
	assert.NotContains(t, inputNamed(t, html, "qb_client_id"), "border-rr-red", "a field that was fine must not be marked")

	// Still no secret echoed, draft or not.
	for _, field := range []string{"qb_client_secret", "qb_webhook_verifier"} {
		assert.NotContains(t, inputNamed(t, html, field), "value=")
	}
}

// The draft drives the inputs; the summary above them keeps describing what is
// stored. Nothing reached the database, and a page that claimed otherwise
// would be telling the staffer their rejected edit had taken.
func TestQBAppPanel_RejectedSaveLeavesTheSummaryOnStoredValues(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{
		QBEnabled: true,
		QBApp: QBAppPanel{
			Configured:       true,
			HasStoredSecrets: true,
			ClientID:         "ABstoredClientId",
			Environment:      domain.QBEnvironmentSandbox,
			Draft: &QBAppDraft{
				ClientID:    "",
				Environment: domain.QBEnvironmentProduction,
			},
		},
		FieldErrors: map[string]string{"qb_client_id": "Enter the client ID from your Intuit app."},
	})

	// The summary names what is billing today.
	assert.Contains(t, html, "ABstoredClientId")
	// The input renders the draft as submitted — cleared stays cleared, rather
	// than being helpfully refilled with a value the staffer just deleted.
	assert.NotContains(t, inputNamed(t, html, "qb_client_id"), `value="ABstoredClientId"`)
	assert.Contains(t, inputNamed(t, html, "qb_client_id"), "border-rr-red")
}

// hx-boost pushes the form's action into history, so a refresh after a
// rejected save GETs whatever it posted to. That has to be a URL with a GET
// route, or the staffer meets a 405 on the page they were told to go fix.
func TestQBAppPanel_FormPostsToATabURLThatAnswersGET(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{QBApp: QBAppPanel{}})

	assert.Contains(t, html, `action="/admin/settings/integrations"`)
	assert.NotContains(t, html, `action="/admin/settings/integrations/quickbooks/app"`)
}

// admin-confirm.js restores focus on cancel with
// returnTo.querySelector('[type="submit"]') against the button's own form. A
// Remove button that pointed at an empty form elsewhere on the page — which is
// what the form= attribute bought before — would leave focus nowhere when the
// dialog was dismissed. So Remove stays inside the form it submits, and Save
// is the one that reaches out.
func TestQBAppPanel_RemoveButtonLivesInsideTheFormItSubmits(t *testing.T) {
	html := renderIntegrations(t, SettingsIntegrationsProps{
		QBEnabled: true,
		QBApp: QBAppPanel{
			Configured:       true,
			HasStoredSecrets: true,
			ClientID:         "ABxxClientId",
		},
	})

	clearForm := formWithAction(t, html, "/admin/settings/integrations/quickbooks/app/clear")
	assert.Contains(t, clearForm, "Remove", "the Remove button must be inside the clear form")
	assert.Contains(t, clearForm, `type="submit"`)
	// The empty stand-in form is gone, and with it the focus trap.
	assert.NotContains(t, html, `id="qb-app-clear"`)

	// Save reaches its form by id instead — it opens no dialog, so nothing
	// needs to restore focus to it.
	assert.Contains(t, html, `form="qb-app-save"`)
	assert.Contains(t, html, `id="qb-app-save"`)
}

// formWithAction returns the markup of the single <form> carrying the given
// action, from its opening tag to its closing one.
func formWithAction(t *testing.T, html, action string) string {
	t.Helper()
	needle := `action="` + action + `"`
	at := strings.Index(html, needle)
	require.NotEqual(t, -1, at, "no form posting to %s", action)
	start := strings.LastIndex(html[:at], "<form")
	require.NotEqual(t, -1, start, "malformed form for %s", action)
	end := strings.Index(html[start:], "</form>")
	require.NotEqual(t, -1, end, "unterminated form for %s", action)
	return html[start : start+end]
}

// An unreadable configuration reaches the disconnected branch — a
// configuration exists, so QBEnabled is true — but the authorisation flow
// needs the client secret and cannot start. Offering Connect there sends the
// staffer to a handler that can only refuse, past a panel that already names
// the real fix.
func TestQBAppPanel_UnreadableWithholdsTheConnectButton(t *testing.T) {
	unreadable := renderIntegrations(t, SettingsIntegrationsProps{
		QBEnabled: true,
		QBApp:     QBAppPanel{Unreadable: true},
	})
	assert.Empty(t, anchorsTo(unreadable, "/admin/settings/integrations/quickbooks/connect"),
		"an unreadable configuration must not offer a connect link")
	assert.Contains(t, unreadable, "encryption key changed")

	// A readable configuration that simply is not connected still offers it —
	// this must not have withheld the button from the ordinary case.
	readable := renderIntegrations(t, SettingsIntegrationsProps{
		QBEnabled: true,
		QBApp:     QBAppPanel{Configured: true, ClientID: "ABxxClientId"},
	})
	assert.NotEmpty(t, anchorsTo(readable, "/admin/settings/integrations/quickbooks/connect"))
}
