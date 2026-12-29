package email

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllowlistDeliversOnlyToTheList(t *testing.T) {
	inner := NewTestSender()
	a := NewAllowlist(inner, " Me@Demo.test , tech@demo.test")

	_, err := a.Send(t.Context(), Message{To: "real@client.com", Bcc: "me@demo.test"})
	require.NoError(t, err, "reported as sent, so the demo looks like a real shop")
	assert.Empty(t, inner.Sent)

	_, err = a.Send(t.Context(), Message{To: "real@client.com, ME@demo.test", Bcc: "other@client.com"})
	require.NoError(t, err)
	require.Len(t, inner.Sent, 1)
	assert.Equal(t, "ME@demo.test", inner.Sent[0].To)
	assert.Empty(t, inner.Sent[0].Bcc)

	_, err = a.SendTemplate(t.Context(), TemplatedMessage{To: "real@client.com"})
	require.NoError(t, err)
	assert.Len(t, inner.Sent, 1)

	_, err = NewAllowlist(inner, "").Send(t.Context(), Message{To: "me@demo.test"})
	require.NoError(t, err)
	assert.Len(t, inner.Sent, 1, "an empty list delivers nothing")
}
