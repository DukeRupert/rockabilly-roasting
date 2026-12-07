package web

import (
	"encoding/json"
	"strings"
)

// redactedValue replaces a value the API does not hand out.
const redactedValue = "[redacted]"

// secretKeys are the field names a secret goes by, lower-cased with "_" and
// "-" removed. Free-form JSON the API returns (a failed job's arguments, an
// audit entry's metadata) has any field by these names replaced, wherever it
// is nested.
var secretKeys = map[string]bool{
	"token": true, "rawtoken": true, "secret": true, "clientsecret": true, "apikey": true,
	"password": true, "passwordhash": true, "secrethash": true, "code": true,
	// A shipping label's URL fetches the label, the customer's address on it.
	"labelurl": true,
	// QuickBooks: the OAuth tokens and the app's own credentials, and the
	// company (realm) id, which is encrypted at rest for Intuit's review.
	"accesstoken": true, "refreshtoken": true, "clientid": true, "realm": true, "realmid": true,
	// A coupon code gives money off to whoever has it.
	"couponcode": true, "couponcodes": true,
}

func isSecretKey(k string) bool {
	k = strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(k))
	return secretKeys[k]
}

// redactSecrets is v with every field named like a secret replaced.
func redactSecrets(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if isSecretKey(k) {
				out[k] = redactedValue
				continue
			}
			out[k] = redactSecrets(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = redactSecrets(e)
		}
		return out
	}
	return v
}

// redactJSON is raw with every field named like a secret replaced. JSON that
// does not parse is not handed out at all.
func redactJSON(raw []byte) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return json.RawMessage("null")
	}
	b, err := json.Marshal(redactSecrets(v))
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

// redactMap is m with every field named like a secret replaced.
func redactMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out, _ := redactSecrets(m).(map[string]any)
	return out
}
