package vision

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reader(t *testing.T, status int, reply string, seen *map[string]any) *NameplateReader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(seen))
		}
		w.WriteHeader(status)
		w.Write([]byte(reply)) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	r := NewNameplateReader("key", []string{"espresso_machine", "grinder"}, []string{"La Marzocco"})
	r.endpoint = srv.URL
	return r
}

func answer(stop, text string) string {
	b, _ := json.Marshal(map[string]any{"stop_reason": stop, "content": []any{map[string]any{"type": "text", "text": text}}})
	return string(b)
}

func TestReadNameplate(t *testing.T) {
	var sent map[string]any
	r := reader(t, 200, answer("end_turn", `{"category":"espresso_machine","make":" La  Marzocco ","model":"Linea PB","serial_number":""}`), &sent)

	n, err := r.Read(t.Context(), []byte("jpeg"), "image/jpeg")
	require.NoError(t, err)
	assert.Equal(t, Nameplate{Category: "espresso_machine", Make: "La Marzocco", Model: "Linea PB"}, *n)
	assert.Equal(t, "claude-haiku-5-5", sent["model"])
}

func TestReadNameplateFailures(t *testing.T) {
	blank := `{"category":"","make":"","model":"","serial_number":""}`
	_, err := reader(t, 200, answer("end_turn", blank), nil).Read(t.Context(), nil, "image/jpeg")
	require.ErrorIs(t, err, ErrUnreadable)

	for name, r := range map[string]*NameplateReader{
		"refused":  reader(t, 200, answer("refusal", ""), nil),
		"cut off":  reader(t, 200, answer("max_tokens", `{"make":"La`), nil),
		"overload": reader(t, 529, `{"error":{"type":"overloaded_error","message":"busy"}}`, nil),
		"not json": reader(t, 200, "<html>", nil),
		"no key":   NewNameplateReader(" ", nil, nil),
	} {
		_, err := r.Read(t.Context(), nil, "image/jpeg")
		require.Error(t, err, name)
		require.NotErrorIs(t, err, ErrUnreadable, name)
	}
}
