package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/api"
)

// The table is what web registers from, the CLI builds commands from and
// describe serves, so its shape is checked here once.
func TestRoutes_TableIsWellFormed(t *testing.T) {
	require.NotEmpty(t, api.Routes)
	names, patterns := map[string]bool{}, map[string]bool{}
	for _, r := range api.Routes {
		assert.NotEmpty(t, r.Name)
		assert.False(t, names[r.Name], "route name %s twice", r.Name)
		names[r.Name] = true
		assert.False(t, patterns[r.Pattern()], "pattern %s twice", r.Pattern())
		patterns[r.Pattern()] = true
		assert.True(t, strings.HasPrefix(r.Path, api.Prefix), "%s is under %s", r.Path, api.Prefix)
		assert.Contains(t, []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, r.Method, r.Name)
		assert.NotEmpty(t, r.Summary, r.Name)
		assert.Equal(t, r.Method != http.MethodGet, r.Write, "%s: anything but a GET is a write", r.Name)
		assert.False(t, r.DryRun && !r.Write, "%s: only a write takes dry_run", r.Name)
		for _, p := range r.Params {
			assert.Contains(t, []string{"path", "query", "body"}, p.In, "%s.%s", r.Name, p.Name)
			if p.In == "path" {
				assert.Contains(t, r.Path, "{"+p.Name+"}", "%s.%s is in the path", r.Name, p.Name)
				assert.True(t, p.Required, "%s.%s: a path parameter is required", r.Name, p.Name)
			}
		}
	}
	assert.True(t, names["whoami"])
	assert.True(t, names["describe"])
}

// Every route names a permission, except the two that say who the caller is
// and what the API offers.
func TestRoutes_EveryRouteNamesAPermission(t *testing.T) {
	for _, r := range api.Routes {
		if r.Name == "whoami" || r.Name == "describe" {
			assert.Empty(t, r.Perm, r.Name)
			continue
		}
		assert.NotEmpty(t, r.Perm, "%s names no permission", r.Name)
	}
}

// describe renders each route's parameters as a JSON Schema object, which is
// what an MCP tool definition takes.
func TestRoute_InputSchema(t *testing.T) {
	r := api.Route{Params: []api.Param{
		{Name: "id", In: "path", Type: "string", Required: true, Help: "Order id"},
		{Name: "status", In: "query", Type: "string", Enum: []string{"paid", "refunded"}},
		{Name: "limit", In: "query", Type: "integer"},
		{Name: "ids", In: "body", Type: "array", Items: "string", Help: "value ids"},
	}}
	s := r.InputSchema()
	assert.Equal(t, "object", s["type"])
	assert.Equal(t, false, s["additionalProperties"])
	assert.Equal(t, []string{"id"}, s["required"])
	props := s["properties"].(map[string]any)
	assert.Equal(t, map[string]any{"type": "string", "description": "Order id"}, props["id"])
	assert.Equal(t, map[string]any{"type": "string", "enum": []string{"paid", "refunded"}}, props["status"])
	assert.Equal(t, map[string]any{"type": "integer"}, props["limit"])
	assert.Equal(t, map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "value ids"}, props["ids"])

	empty := api.Route{}.InputSchema()
	assert.Equal(t, map[string]any{}, empty["properties"])
	assert.NotContains(t, empty, "required")
}

// Error codes default from the status.
func TestCodeForStatus(t *testing.T) {
	for status, code := range map[int]string{
		http.StatusUnauthorized:          "unauthenticated",
		http.StatusForbidden:             "permission_denied",
		http.StatusNotFound:              "not_found",
		http.StatusMethodNotAllowed:      "method_not_allowed",
		http.StatusConflict:              "conflict",
		http.StatusBadRequest:            "invalid",
		http.StatusUnprocessableEntity:   "invalid",
		http.StatusRequestEntityTooLarge: "invalid",
		http.StatusTooManyRequests:       "rate_limited",
		http.StatusServiceUnavailable:    "unavailable",
		http.StatusInternalServerError:   "internal",
		http.StatusBadGateway:            "internal",
	} {
		assert.Equal(t, code, api.CodeForStatus(status), "%d", status)
	}
}

// An array is a body parameter of strings: a query or path has no way to
// carry one, and the CLI and hiri mcp convert only strings.
func TestRoutes_ArraysAreBodyParamsOfStrings(t *testing.T) {
	for _, r := range api.Routes {
		for _, p := range r.Params {
			if p.Type == "array" {
				assert.Equal(t, "body", p.In, "%s %s", r.Name, p.Name)
				assert.Equal(t, "string", p.Items, "%s %s", r.Name, p.Name)
			} else {
				assert.Empty(t, p.Items, "%s %s: only an array has items", r.Name, p.Name)
			}
		}
	}
}
