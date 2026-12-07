package newsletter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSubscribeSendsListmonkPublicRequest(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/public/subscription", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"data":{"has_optin":true}}`))
	}))
	defer srv.Close()

	c := New(srv.URL+"/", " list-uuid ")
	require.NoError(t, c.Subscribe(context.Background(), "fan@example.com", "  Feyre "))

	assert.Equal(t, "fan@example.com", got["email"])
	assert.Equal(t, "Feyre", got["name"])
	assert.Equal(t, []any{"list-uuid"}, got["list_uuids"])
}

func TestSubscribeOmitsEmptyName(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
	}))
	defer srv.Close()

	require.NoError(t, New(srv.URL, "l").Subscribe(context.Background(), "fan@example.com", ""))
	_, hasName := got["name"]
	assert.False(t, hasName, "listmonk derives a name from the address when none is sent")
}

func TestSubscribeStatuses(t *testing.T) {
	for _, tc := range []struct {
		status   int
		rejected bool
		ok       bool
	}{
		{http.StatusOK, false, true},
		{http.StatusBadRequest, true, false},
		{http.StatusUnprocessableEntity, true, false},
		{http.StatusInternalServerError, false, false},
		{http.StatusFound, false, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		c := New(srv.URL, "l")
		c.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		err := c.Subscribe(context.Background(), "fan@example.com", "")
		srv.Close()

		assert.Equal(t, tc.ok, err == nil, "status %d", tc.status)
		assert.Equal(t, tc.rejected, errors.Is(err, ErrRejected), "status %d", tc.status)
	}
}

func TestDisabledClientCallsNothing(t *testing.T) {
	for _, c := range []*Client{nil, New("", "l"), New("https://x", "")} {
		assert.False(t, c.Enabled())
		assert.NoError(t, c.Subscribe(context.Background(), "fan@example.com", ""))
	}
}
