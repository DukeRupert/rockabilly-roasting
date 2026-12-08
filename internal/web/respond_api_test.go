package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/logging"
)

// Under /api/v1/ every error is api.ErrorBody: the sentinel's own sentence,
// the code its status means, and the request id. An unmapped error still says
// only "internal server error".
func TestError_APIRequestGetsTheErrorBody(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{app.ErrPermissionDenied, http.StatusForbidden, api.CodePermissionDenied},
		{errors.New("pq: secret detail"), http.StatusInternalServerError, api.CodeInternal},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
		ctx := logging.WithRequestID(domain.WithAPIRequest(req.Context()), "req-7")
		rec := httptest.NewRecorder()

		Error(rec, req.WithContext(ctx), c.err)

		assert.Equal(t, c.status, rec.Code)
		var body api.ErrorBody
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, c.code, body.Code)
		assert.Equal(t, "req-7", body.RequestID)
		assert.NotContains(t, body.Error, "secret detail")
	}
}

// Every way a presented token fails answers the same fixed 401: the reason
// (expired, revoked, unknown, owner inactive) stays in the log, so a caller
// probing tokens learns nothing.
func TestError_TokenFailureSaysOnlyInvalidToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	ctx := logging.WithRequestID(domain.WithAPIRequest(req.Context()), "req-8")
	rec := httptest.NewRecorder()

	Error(rec, req.WithContext(ctx), fmt.Errorf("authenticate: token revoked: %w", app.ErrAPITokenInvalid))

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	var body api.ErrorBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "invalid token", body.Error)
	assert.Equal(t, api.CodeUnauthenticated, body.Code)
}
