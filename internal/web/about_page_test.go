package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/platform/email"
)

// setLocalDelivery switches local delivery for one test and restores it.
func setLocalDelivery(t *testing.T, on bool) {
	t.Helper()
	ctx := context.Background()
	var before bool
	var zips []string
	require.NoError(t, testPool.QueryRow(ctx, `SELECT local_delivery_enabled, local_zip_codes FROM shipping_config LIMIT 1`).Scan(&before, &zips))
	_, err := testPool.Exec(ctx, `UPDATE shipping_config SET local_delivery_enabled = $1, local_zip_codes = $2`, on, []string{"99336"})
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE shipping_config SET local_delivery_enabled = $1, local_zip_codes = $2`, before, zips)
	})
}

func TestAboutPageSaysLocalDeliveryOnlyWhenOffered(t *testing.T) {
	d := newSubscribeDeps(t)
	get := func() string {
		w := httptest.NewRecorder()
		d.handleAboutPage(w, httptest.NewRequest(http.MethodGet, "/about", nil))
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	setLocalDelivery(t, true)
	assert.Contains(t, get(), "deliver locally around the Tri-Cities")
	setLocalDelivery(t, false)
	assert.NotContains(t, get(), "deliver locally")
}

func postContact(d *Deps, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/about/contact", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	d.handleContactSubmit(w, r)
	return w
}

// A sent message lands on the form, where "Message sent!" is: the form is
// at the bottom of the page now.
func TestContactSubmitLandsOnTheConfirmation(t *testing.T) {
	d := newSubscribeDeps(t)
	mail := email.NewTestSender()
	d.Mailer = mail
	d.StaffEmail = "staff@example.com"

	w := postContact(d, url.Values{"name": {"Pat"}, "email": {"pat@example.com"}, "subject": {"Hi"}, "message": {"Hello there"}})
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/about?sent=1#contact", w.Header().Get("Location"))
	require.Len(t, mail.Sent, 1)
	assert.Equal(t, "Contact: Hi", mail.Sent[0].Subject)

	// A missing field renders the page with the error and sends nothing.
	w = postContact(d, url.Values{"name": {"Pat"}, "email": {"pat@example.com"}, "subject": {""}, "message": {"x"}})
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Please fill in all fields.")
	assert.Contains(t, w.Body.String(), "How we roast.")
	assert.Len(t, mail.Sent, 1)

	// The honeypot is accepted quietly, and nothing is sent.
	w = postContact(d, url.Values{"website": {"spam"}, "name": {"Bot"}})
	assert.Equal(t, "/about?sent=1#contact", w.Header().Get("Location"))
	assert.Len(t, mail.Sent, 1)
}
