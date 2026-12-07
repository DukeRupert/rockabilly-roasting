// Package redact removes secrets from free-form data before it is stored or
// handed out: a background job's arguments and error text, and an audit
// entry's metadata. It works by field name, for JSON, and by URL, for text.
package redact

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Value replaces whatever is withheld.
const Value = "[redacted]"

// secretKeys are the field names a secret goes by, lower-cased with "_" and
// "-" removed. Any field by these names is replaced, wherever it is nested,
// including inside a string that holds JSON: dismissing a failed job records
// its arguments as one raw-JSON string, and the sign-in email jobs (magic
// link, password reset, invite, email verify) carry the customer's raw_token
// there.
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

// Any is v with every field named like a secret replaced, and every URL in
// its strings cut to its host (Text).
func Any(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if isSecretKey(k) {
				out[k] = Value
				continue
			}
			out[k] = Any(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = Any(e)
		}
		return out
	case string:
		// A string holding JSON is redacted as JSON; any other string as
		// text. A job's last error, stored on dismissal before the audit
		// log redacted it, is read back through here.
		if t := JSONString(x); t != x {
			return t
		}
		return Text(x)
	}
	return v
}

// JSONString is s redacted as JSON when it holds a JSON object or array, and
// s unchanged otherwise. A string that looks like JSON but does not parse is
// withheld rather than guessed at.
func JSONString(s string) string {
	t := strings.TrimSpace(s)
	if t == "" || (t[0] != '{' && t[0] != '[') {
		return s
	}
	var inner any
	if err := json.Unmarshal([]byte(t), &inner); err != nil {
		return Value
	}
	b, err := json.Marshal(Any(inner))
	if err != nil {
		return Value
	}
	return string(b)
}

// JSON is raw with every field named like a secret replaced. JSON that does
// not parse is not handed out at all.
func JSON(raw []byte) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return json.RawMessage("null")
	}
	b, err := json.Marshal(Any(v))
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

// Map is m with every field named like a secret replaced.
func Map(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out, _ := Any(m).(map[string]any)
	return out
}

var urlPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)

// Text is free text, an error message, with every URL cut to its scheme and
// host. A failed job's error names the URL it was fetching, and the URL is
// where the secret is: a shipping label's (which fetches the label), or a
// QuickBooks API path (which holds the company's realm id). The host is kept
// so the error still says which service failed.
func Text(s string) string {
	return urlPattern.ReplaceAllStringFunc(s, func(match string) string {
		// Punctuation that ends a sentence or a wrapped error ("...pdf: 403")
		// belongs to the text, not the URL.
		raw := strings.TrimRight(match, ".,;:)]")
		tail := match[len(raw):]
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return Value + tail
		}
		if strings.Trim(u.Path, "/") == "" && u.RawQuery == "" && u.Fragment == "" && u.User == nil {
			return u.Scheme + "://" + u.Host + tail
		}
		return u.Scheme + "://" + u.Host + "/" + Value + tail
	})
}
