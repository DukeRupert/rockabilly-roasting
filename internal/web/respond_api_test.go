package web

import (
	"encoding/json"
	"errors"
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
