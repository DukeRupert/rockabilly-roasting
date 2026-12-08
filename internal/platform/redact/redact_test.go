package redact

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every name a secret goes by is replaced, in any case or spelling of its
// separators. Listed here, not read from secretKeys, so dropping one fails.
func TestEverySecretName(t *testing.T) {
	for _, k := range []string{
		"token", "raw_token", "rawToken", "secret", "client_secret", "api_key", "API-Key",
		"password", "password_hash", "secret_hash", "code", "label_url", "access_token",
		"refresh_token", "client_id", "realm", "realm_id", "coupon_code", "coupon_codes",
	} {
		got := Map(map[string]any{k: "x", "keep": "y"})
		assert.Equal(t, Value, got[k], k)
		assert.Equal(t, "y", got["keep"], k)
	}
	assert.Equal(t, "a note", Any("a note"), "a plain string is left alone")
	assert.Equal(t, Value, Any(`{"raw_token": "x"`), "JSON-looking but broken is withheld")
}

// A job's arguments are handed out with any field named like a secret
// replaced, however deep, and JSON that does not parse not at all.
func TestJSON(t *testing.T) {
	got := JSON([]byte(`{"order_id":"o1","realm_id":"9341","nested":{"accessToken":"a","items":[{"Label-URL":"u","sku":"RR"}]}}`))
	var v map[string]any
	require.NoError(t, json.Unmarshal(got, &v))
	assert.Equal(t, "o1", v["order_id"])
	assert.Equal(t, Value, v["realm_id"])
	nested := v["nested"].(map[string]any)
	assert.Equal(t, Value, nested["accessToken"])
	item := nested["items"].([]any)[0].(map[string]any)
	assert.Equal(t, Value, item["Label-URL"])
	assert.Equal(t, "RR", item["sku"])
	assert.Equal(t, "null", string(JSON([]byte(`{not json`))))
}

// A string holding JSON, as a dismissed job's arguments are stored, comes
// back as JSON with its secrets replaced: objects, arrays, and leading space.
func TestJSONString(t *testing.T) {
	assert.Equal(t, `{"customer_id":"c1","raw_token":"[redacted]"}`, JSONString(`{"customer_id":"c1","raw_token":"SIGNIN"}`))
	assert.Equal(t, `[{"token":"[redacted]"}]`, JSONString(`[{"token":"t"}]`))
	assert.Equal(t, `{"token":"[redacted]"}`, JSONString("  \n{\"token\":\"t\"}"))
	assert.Equal(t, "plain text", JSONString("plain text"))
}

// Error text keeps the service's host and loses the rest of every URL: the
// label URL in a failed label fetch, and the realm id in a QuickBooks path.
func TestText(t *testing.T) {
	label := Text("store label in R2: fetch label from https://shippo-delivery.s3.amazonaws.com/abc123.pdf?Signature=XYZ: 403")
	assert.Equal(t, "store label in R2: fetch label from https://shippo-delivery.s3.amazonaws.com/[redacted]: 403", label)
	assert.NotContains(t, label, "abc123")
	assert.NotContains(t, label, "XYZ")

	qb := Text(`create invoice: Post "https://quickbooks.api.intuit.com/v3/company/9341457814175528/invoice?minorversion=75": dial tcp: i/o timeout`)
	assert.NotContains(t, qb, "9341457814175528")
	assert.Contains(t, qb, "https://quickbooks.api.intuit.com/[redacted]")
	assert.Contains(t, qb, "dial tcp: i/o timeout")

	assert.Equal(t, "down: https://api.example.com", Text("down: https://api.example.com"))
	assert.Equal(t, "get http://files.example.com/"+Value+": refused", Text("get http://files.example.com/x/label.pdf: refused"))
	assert.Equal(t, "bad "+Value+" here", Text("bad http://[::1 here"), "a URL that does not parse is withheld whole")
	assert.Equal(t, "no url here", Text("no url here"))
}

// A plain string in metadata, as a job's last error was stored on dismissal
// before this package redacted it, has its URLs cut when it is read back.
func TestMap_CutsURLsInPlainStrings(t *testing.T) {
	got := Map(map[string]any{
		"last_error": "fetch label from https://files.example.com/abc123.pdf: 403",
		"note":       "no url",
	})
	assert.Equal(t, "fetch label from https://files.example.com/"+Value+": 403", got["last_error"])
	assert.Equal(t, "no url", got["note"])
}
