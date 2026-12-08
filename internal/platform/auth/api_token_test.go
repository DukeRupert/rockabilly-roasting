package auth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/platform/auth"
)

// A token reads hiri_pat_<id>_<secret>: the row's id without hyphens, and 32
// random bytes, base64url without padding. The prefix makes a leaked token
// easy to grep for.
func TestAPIToken_FormatAndParse(t *testing.T) {
	id := uuid.New()
	secret, err := auth.NewAPITokenSecret()
	require.NoError(t, err)

	raw := auth.FormatAPIToken(id, secret)
	assert.True(t, strings.HasPrefix(raw, "hiri_pat_"+strings.ReplaceAll(id.String(), "-", "")+"_"), raw)

	gotID, gotSecret, err := auth.ParseAPIToken(raw)
	require.NoError(t, err)
	assert.Equal(t, id, gotID)
	assert.Equal(t, secret, gotSecret)
}

// The secret is 32 bytes from crypto/rand, so two are never the same, and
// base64url may put an underscore in it: the parser splits on the id's fixed
// width, not on the last underscore.
func TestAPIToken_Secret(t *testing.T) {
	seen := map[string]bool{}
	underscore := false
	for range 200 {
		s, err := auth.NewAPITokenSecret()
		require.NoError(t, err)
		b, err := base64.RawURLEncoding.DecodeString(s)
		require.NoError(t, err)
		require.Len(t, b, 32)
		require.False(t, seen[s], "a secret repeated")
		seen[s] = true
		if strings.Contains(s, "_") {
			underscore = true
			id := uuid.New()
			gotID, got, err := auth.ParseAPIToken(auth.FormatAPIToken(id, s))
			require.NoError(t, err)
			assert.Equal(t, id, gotID)
			assert.Equal(t, s, got)
		}
	}
	assert.True(t, underscore, "200 secrets with no underscore; the split case went untested")
}

func TestAPIToken_ParseRefusesMalformed(t *testing.T) {
	id := strings.ReplaceAll(uuid.NewString(), "-", "")
	secret, err := auth.NewAPITokenSecret()
	require.NoError(t, err)
	short := base64.RawURLEncoding.EncodeToString(make([]byte, 16))

	for name, raw := range map[string]string{
		"empty":            "",
		"no prefix":        id + "_" + secret,
		"other prefix":     "hiri_pak_" + id + "_" + secret,
		"bearer prefix":    "Bearer hiri_pat_" + id + "_" + secret,
		"short id":         "hiri_pat_" + id[:31] + "_" + secret,
		"hyphenated id":    "hiri_pat_" + uuid.NewString() + "_" + secret,
		"upper-case id":    "hiri_pat_" + strings.ToUpper(id) + "_" + secret,
		"no separator":     "hiri_pat_" + id + secret,
		"no secret":        "hiri_pat_" + id + "_",
		"short secret":     "hiri_pat_" + id + "_" + short,
		"padded secret":    "hiri_pat_" + id + "_" + secret + "=",
		"not base64url":    "hiri_pat_" + id + "_" + strings.Repeat("+", 43),
		"trailing space":   "hiri_pat_" + id + "_" + secret + " ",
		"trailing newline": "hiri_pat_" + id + "_" + secret + "\n",
	} {
		_, _, err := auth.ParseAPIToken(raw)
		assert.ErrorIs(t, err, auth.ErrMalformedAPIToken, name)
	}
}

// What is stored is the SHA-256 hex of the secret, never the secret.
func TestAPIToken_Hash(t *testing.T) {
	sum := sha256.Sum256([]byte("abc"))
	assert.Equal(t, hex.EncodeToString(sum[:]), auth.HashAPITokenSecret("abc"))
}
