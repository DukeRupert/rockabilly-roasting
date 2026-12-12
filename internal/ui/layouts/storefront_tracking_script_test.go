package layouts

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// trackingScript is the inline script that defines rrTrack, as the page
// ships it.
func trackingScript(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, Storefront(StorefrontProps{Title: "t"}).Render(context.Background(), &buf))
	for _, m := range regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(buf.String(), -1) {
		if regexp.MustCompile(`window\.rrTrack = function`).MatchString(m[1]) {
			return m[1]
		}
	}
	t.Fatal("no rrTrack script in the layout")
	return ""
}

// trackedEvent is one gtag('event', ...) call the script made.
type trackedEvent struct {
	Name   string         `json:"name"`
	Params map[string]any `json:"params"`
}

// runTracking runs the layout's tracking script in node against a stand-in
// page, then the scenario (plain JS with access to fire(type) and setTitle),
// and returns every gtag event in order.
func runTracking(t *testing.T, cookie, scenario string) []trackedEvent {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	harness := `
const events = [];
const listeners = {};
let cookieJar = ` + mustJSON(t, cookie) + `;
global.window = global;
global.location = { href: 'https://shop.test/', pathname: '/', search: '' };
global.sessionStorage = (() => { const s = {}; return { getItem: k => s[k] || null, setItem: (k, v) => { s[k] = v; } }; })();
global.document = {
  // As in the browser: the script runs in <head> before <title> is parsed.
  title: '',
  readyState: 'loading',
  get cookie() { return cookieJar; },
  set cookie(v) { if (/Max-Age=0/.test(v)) { const name = v.split('=')[0]; cookieJar = cookieJar.split(/;\s*/).filter(c => !c.startsWith(name + '=')).join('; '); } },
  addEventListener: (type, fn) => { (listeners[type] = listeners[type] || []).push(fn); },
};
global.addEventListener = document.addEventListener;
global.dataLayer = { push: (args) => { if (args[0] === 'event') events.push({ name: args[1], params: args[2] }); } };
function fire(type) { (listeners[type] || []).forEach(fn => fn({ detail: {} })); }
function go(path, title) { location.href = 'https://shop.test' + path; location.pathname = path; fire('htmx:pushedIntoHistory'); document.title = title; fire('htmx:afterSettle'); }
` + trackingScript(t) + `
document.title = 'Home';
document.readyState = 'interactive';
fire('DOMContentLoaded');
` + scenario + `
process.stdout.write(JSON.stringify(events));
`
	file := filepath.Join(t.TempDir(), "tracking.js")
	require.NoError(t, os.WriteFile(file, []byte(harness), 0o600))
	out, err := exec.Command(node, file).CombinedOutput()
	require.NoError(t, err, string(out))
	var events []trackedEvent
	require.NoError(t, json.Unmarshal(out, &events), string(out))
	return events
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func named(events []trackedEvent, name string) []trackedEvent {
	var out []trackedEvent
	for _, e := range events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

func TestTracking_BoostedNavigationSendsTheNewPagesTitle(t *testing.T) {
	// htmx pushes the address before it swaps the page in and sets the title
	// as the swap settles; go() replays that order.
	events := runTracking(t, "", `go('/subscriptions', 'The Daily Grind'); go('/catalog', 'Shop Coffee');`)
	views := named(events, "page_view")
	require.Len(t, views, 3)
	assert.Equal(t, "Home", views[0].Params["page_title"])
	assert.Equal(t, "The Daily Grind", views[1].Params["page_title"])
	assert.Equal(t, "/subscriptions", views[1].Params["page_path"])
	assert.Equal(t, "Shop Coffee", views[2].Params["page_title"])
	assert.Equal(t, "/catalog", views[2].Params["page_path"])
}

func TestTracking_ASettleWithoutANavigationSendsNothing(t *testing.T) {
	// A cart badge refresh or a form swap settles too; only a history push is
	// a page.
	events := runTracking(t, "", `fire('htmx:afterSettle'); fire('htmx:afterSettle');`)
	assert.Len(t, named(events, "page_view"), 1)
}

func TestTracking_OfferAppliedByLinkOnce(t *testing.T) {
	events := runTracking(t, "rr_other=1; rr_offer_link=WELCOME50", `go('/subscriptions', 'Next');`)
	offers := named(events, "offer_applied")
	require.Len(t, offers, 1, "sent once, not again on the next page")
	assert.Equal(t, "WELCOME50", offers[0].Params["coupon"])
	assert.Equal(t, "link", offers[0].Params["source"])
	assert.Equal(t, "G-5L4668EW6X", offers[0].Params["send_to"])

	assert.Empty(t, named(runTracking(t, "rr_offer_link=%3Cscript%3E", ""), "offer_applied"),
		"nothing that isn't a code")
}

func TestTracking_PurchaseCarriesOrderTypeAndTheDiscountedSubtotal(t *testing.T) {
	events := runTracking(t, "", `rrPurchase({transaction_id: 'ORD-1', currency: 'USD', value_cents: 810, tax_cents: 70, shipping_cents: 600, coupon: 'WELCOME50', order_type: 'subscription', items: []});`)
	purchase := named(events, "purchase")
	require.Len(t, purchase, 1)
	assert.InDelta(t, 8.10, purchase[0].Params["value"], 0.001)
	assert.Equal(t, "subscription", purchase[0].Params["order_type"])
	assert.Equal(t, "WELCOME50", purchase[0].Params["coupon"])

	conversion := named(events, "conversion")
	require.Len(t, conversion, 1)
	assert.InDelta(t, 8.10, conversion[0].Params["value"], 0.001, "Google Ads gets the same value")
	_, hasItems := conversion[0].Params["items"]
	assert.False(t, hasItems, "Google Ads never gets what was bought")
}
