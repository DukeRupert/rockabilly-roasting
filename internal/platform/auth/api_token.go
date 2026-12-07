package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// A personal access token reads hiri_pat_<id>_<secret>. <id> is the token
// row's UUID without hyphens, 32 lower-case hex characters, so the row is
// found without a hash lookup; <secret> is 32 random bytes, base64url with no
// padding (43 characters). The prefix makes a leaked token easy to grep for.
// Only the secret's hash is stored (HashAPITokenSecret).
const (
	apiTokenPrefix      = "hiri_pat_"
	apiTokenIDLen       = 32
	apiTokenSecretBytes = 32
)

var apiTokenSecretLen = base64.RawURLEncoding.EncodedLen(apiTokenSecretBytes)

// ErrMalformedAPIToken is any string that is not a well-formed token.
var ErrMalformedAPIToken = errors.New("malformed api token")

// NewAPITokenSecret returns a fresh secret from crypto/rand.
func NewAPITokenSecret() (string, error) {
	b := make([]byte, apiTokenSecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("api token secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// FormatAPIToken is the token string for the row id and secret.
func FormatAPIToken(id uuid.UUID, secret string) string {
	return apiTokenPrefix + hex.EncodeToString(id[:]) + "_" + secret
}

// ParseAPIToken splits a token string into its row id and secret. It splits
// on the id's fixed width rather than on an underscore, because base64url
// puts underscores in secrets. Anything else is ErrMalformedAPIToken.
func ParseAPIToken(raw string) (uuid.UUID, string, error) {
	rest, ok := strings.CutPrefix(raw, apiTokenPrefix)
	if !ok || len(rest) != apiTokenIDLen+1+apiTokenSecretLen || rest[apiTokenIDLen] != '_' {
		return uuid.Nil, "", ErrMalformedAPIToken
	}
	idHex, secret := rest[:apiTokenIDLen], rest[apiTokenIDLen+1:]
	if strings.ToLower(idHex) != idHex {
		return uuid.Nil, "", ErrMalformedAPIToken
	}
	idBytes, err := hex.DecodeString(idHex)
	if err != nil {
		return uuid.Nil, "", ErrMalformedAPIToken
	}
	id, err := uuid.FromBytes(idBytes)
	if err != nil {
		return uuid.Nil, "", ErrMalformedAPIToken
	}
	if b, err := base64.RawURLEncoding.Strict().DecodeString(secret); err != nil || len(b) != apiTokenSecretBytes {
		return uuid.Nil, "", ErrMalformedAPIToken
	}
	return id, secret, nil
}

// HashAPITokenSecret is what is stored for a secret: its SHA-256, in hex.
func HashAPITokenSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
