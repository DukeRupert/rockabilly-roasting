package ratelimit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

// A refusal under /api/v1/ is the API's JSON error body, with Retry-After
// and the request id the response already carries; anywhere else it stays
// the plain-text sentence the pages show.
func TestRefuse_AnswersTheAPIInJSON(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req = req.WithContext(domain.WithAPIRequest(req.Context()))
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Request-ID", "req-9")

	Refuse(rec, req, time.Now().Add(90*time.Second))

	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.NotEmpty(t, rec.Header().Get("Retry-After"))
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "rate_limited", body["code"])
	assert.Equal(t, "req-9", body["request_id"])
	assert.NotEmpty(t, body["error"])
}

func TestRefuse_PagesStayPlainText(t *testing.T) {
	rec := httptest.NewRecorder()
	Refuse(rec, httptest.NewRequest(http.MethodPost, "/login", nil), time.Now().Add(time.Minute))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/plain")
}
