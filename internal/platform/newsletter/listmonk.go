// Package newsletter subscribes storefront visitors to the shop's mailing list
// in listmonk (https://listmonk.app), which Firefly self-hosts. Forms post to
// Hiri and Hiri posts to listmonk, so the honeypot, Turnstile and the per-IP
// rate limiter run before any address reaches the list.
//
// It uses listmonk's public subscription endpoint, which needs no credential:
// the list's UUID is the only setting, and listmonk refuses private lists
// there. Lists are double opt-in, so listmonk mails each new address a
// confirmation link and sends it nothing else until that is clicked.
package newsletter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrRejected is returned when listmonk answers but refuses the address
// (malformed, blocklisted, or the list is not public). Treat it as a
// user-facing failure, not an outage.
var ErrRejected = errors.New("newsletter: address rejected")

// Client posts subscribe requests to listmonk. A Client without a base URL or
// a list UUID is a no-op: Subscribe returns nil without calling out, so local
// dev and tests run without a live list. Production must set both.
type Client struct {
	BaseURL  string
	ListUUID string
	HTTP     *http.Client
}

// New returns a Client with a 10-second HTTP timeout. Empty baseURL or
// listUUID disables it (no-op mode).
func New(baseURL, listUUID string) *Client {
	return &Client{
		BaseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		ListUUID: strings.TrimSpace(listUUID),
		HTTP:     &http.Client{Timeout: 10 * time.Second},
	}
}

// Enabled reports whether the client will actually call listmonk.
func (c *Client) Enabled() bool {
	return c != nil && c.BaseURL != "" && c.ListUUID != ""
}

// Subscribe adds email to the configured list; name may be empty, and
// listmonk then uses the part of the address before the @. An address already
// in listmonk is added to the list rather than refused. Returns ErrRejected
// when listmonk refuses the address, or a wrapped error on transport failures
// and unexpected status codes.
func (c *Client) Subscribe(ctx context.Context, email, name string) error {
	if !c.Enabled() {
		return nil
	}

	payload, err := json.Marshal(struct {
		Email     string   `json:"email"`
		Name      string   `json:"name,omitempty"`
		ListUUIDs []string `json:"list_uuids"`
	}{email, strings.TrimSpace(name), []string{c.ListUUID}})
	if err != nil {
		return fmt.Errorf("newsletter: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/public/subscription", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("newsletter: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("newsletter: subscribe call: %w", err)
	}
	defer resp.Body.Close()

	// Read a bounded prefix so a misbehaving upstream can't stream us to death.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<13)) //nolint:errcheck // only quoted in an error; a short read quotes less

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: status %d: %s", ErrRejected, resp.StatusCode, strings.TrimSpace(string(body)))
	default:
		return fmt.Errorf("newsletter: subscribe status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}
