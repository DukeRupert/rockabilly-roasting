package storefront

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAccountReferralCardCopyMyLink(t *testing.T) {
	render := func(ref AccountReferral) string {
		var buf bytes.Buffer
		require.NoError(t, accountReferralCard(ref).Render(context.Background(), &buf))
		return buf.String()
	}

	link := "https://rockabillyroasting.com/subscriptions?promo=SAM-7K2Q"
	body := render(AccountReferral{Code: "SAM-7K2Q", Link: link, Offer: "50% off (up to $30)"})
	assert.Contains(t, body, "Copy code")
	assert.Contains(t, body, "Copy my link")
	assert.Contains(t, body, `data-link="`+link+`"`)
	assert.Contains(t, body, "Use Copy my link to send a friend straight to the offer.")

	// No link, no link button: the code still works on its own.
	body = render(AccountReferral{Code: "SAM-7K2Q", Offer: "50% off"})
	assert.Contains(t, body, "Copy code")
	assert.NotContains(t, body, "Copy my link")
}
