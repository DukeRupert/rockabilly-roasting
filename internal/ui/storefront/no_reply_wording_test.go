package storefront

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Shop mail is sent from a noreply address. The pages linked from those
// emails (expired switch-to-pickup, undo-skip and card-update links, a broken
// unsubscribe) must not tell the customer to reply to it: they name
// info@rockabillyroasting.com instead.
func TestPages_NeverAskForAReplyToEmail(t *testing.T) {
	askForReply := regexp.MustCompile(`(?i)\b(hit reply|reply to (the|your|any|this|our)\b)`)
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".templ") {
			continue
		}
		b, err := os.ReadFile(e.Name())
		require.NoError(t, err)
		if m := askForReply.Find(b); m != nil {
			t.Errorf("%s asks the customer to reply (%q); point them at info@rockabillyroasting.com", e.Name(), m)
		}
	}
}
