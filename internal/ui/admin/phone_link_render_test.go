package admin

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPhoneLink(t *testing.T) {
	render := func(phone string) string {
		var buf bytes.Buffer
		require.NoError(t, PhoneLink(phone, "text-xs").Render(context.Background(), &buf))
		return buf.String()
	}

	html := render("(509) 555-0142")
	assert.Contains(t, html, `href="tel:+15095550142"`)
	assert.Contains(t, html, ">(509) 555-0142</a>", "shown as the customer typed it")

	html = render("ask for Pat")
	assert.NotContains(t, html, "<a")
	assert.Contains(t, html, "ask for Pat")
}
