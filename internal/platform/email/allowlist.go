package email

import (
	"context"
	"log/slog"
	"strings"
)

// Allowlist is a Sender that delivers only to listed addresses, for a demo that
// must never write to anybody else.
//
// Mail to anyone else is logged and reported as sent. The demo's clients are
// invented and their addresses go nowhere, and the screens should look the way
// they would for a real shop.
type Allowlist struct {
	next    Sender
	allowed map[string]bool
}

// NewAllowlist wraps next. addresses is comma-separated; an empty list delivers
// nothing at all.
func NewAllowlist(next Sender, addresses string) *Allowlist {
	a := &Allowlist{next: next, allowed: map[string]bool{}}
	for _, addr := range strings.Split(addresses, ",") {
		if addr = strings.ToLower(strings.TrimSpace(addr)); addr != "" {
			a.allowed[addr] = true
		}
	}
	return a
}

func (a *Allowlist) filter(list string) string {
	var keep []string
	for _, addr := range strings.Split(list, ",") {
		if addr = strings.TrimSpace(addr); a.allowed[strings.ToLower(addr)] {
			keep = append(keep, addr)
		}
	}
	return strings.Join(keep, ", ")
}

// Send implements Sender.
func (a *Allowlist) Send(ctx context.Context, msg Message) (*SendResult, error) {
	msg.To, msg.Bcc = a.filter(msg.To), a.filter(msg.Bcc)
	if msg.To == "" {
		slog.InfoContext(ctx, "demo mode: email not delivered, address is not on the list", "tag", msg.Tag)
		return &SendResult{MessageID: "demo"}, nil
	}
	return a.next.Send(ctx, msg)
}

// SendTemplate implements Sender.
func (a *Allowlist) SendTemplate(ctx context.Context, msg TemplatedMessage) (*SendResult, error) {
	msg.To = a.filter(msg.To)
	if msg.To == "" {
		slog.InfoContext(ctx, "demo mode: email not delivered, address is not on the list", "tag", msg.Tag)
		return &SendResult{MessageID: "demo"}, nil
	}
	return a.next.SendTemplate(ctx, msg)
}
