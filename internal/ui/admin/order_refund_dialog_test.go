package admin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/domain"
)

func refundableProps(customer *uuid.UUID, activity ...domain.AuditEntry) OrderShowProps {
	return OrderShowProps{
		Order: &domain.Order{
			ID: uuid.New(), CustomerID: customer, Total: 3600,
			Status: domain.OrderStatusConfirmed, PaymentStatus: domain.PaymentStatusCaptured,
		},
		Activity:   activity,
		MerchantTZ: time.UTC,
	}
}

// partialRefundEntry is the audit record ApplyStripeRefund writes, with its
// metadata round-tripped through JSON as reading it from the database does.
func partialRefundEntry(t *testing.T, total, remaining int) domain.AuditEntry {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"total_refunded": total, "remaining_refundable": remaining})
	require.NoError(t, err)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(raw, &meta))
	return domain.AuditEntry{Action: "order.partially_refunded", Metadata: meta}
}

func TestRefundAmounts(t *testing.T) {
	id := uuid.New()
	first, second := partialRefundEntry(t, 1000, 2600), partialRefundEntry(t, 1500, 2100)
	cases := map[string]struct {
		activity            []domain.AuditEntry
		refunded, remaining int
	}{
		"nothing refunded":      {nil, 0, 3600},
		"newest first":          {[]domain.AuditEntry{second, first}, 1500, 2100},
		"webhooks out of order": {[]domain.AuditEntry{first, second}, 1500, 2100},
		"entry with no amounts": {[]domain.AuditEntry{{Action: "order.partially_refunded"}}, 0, 3600},
	}
	for name, c := range cases {
		refunded, remaining := refundAmounts(refundableProps(&id, c.activity...))
		assert.Equal(t, c.refunded, refunded, name)
		assert.Equal(t, c.remaining, remaining, name)
	}
}

func TestRefundDialog_AfterPartialNamesOnlyWhatIsLeft(t *testing.T) {
	id := uuid.New()
	html := renderPage(t, OrderShowContent(refundableProps(&id, partialRefundEntry(t, 1500, 2100))))

	assert.Contains(t, html, "Refund $21.00 to the customer?")
	assert.Contains(t, html, "$15.00 of this order has already been refunded")
	assert.NotContains(t, html, "Refund $36.00")
}

func TestRefundDialog_SaysWhoGetsEmailed(t *testing.T) {
	id := uuid.New()
	html := renderPage(t, OrderShowContent(refundableProps(&id)))
	assert.Contains(t, html, "Refund $36.00 to the customer?")
	assert.Contains(t, html, "Hiri emails the customer a refund confirmation")
	assert.NotContains(t, html, "Hiri does not")

	guest := renderPage(t, OrderShowContent(refundableProps(nil)))
	assert.NotContains(t, guest, "Hiri emails the customer")
}

// A refunded order is terminal: it leaves the queue and cannot be packed,
// shipped or cancelled, so the dialog must not send staff off to cancel it.
func TestRefundDialog_SaysTheOrderIsFinished(t *testing.T) {
	id := uuid.New()
	props := refundableProps(&id)
	html := renderPage(t, OrderShowContent(props))
	assert.Contains(t, html, "can no longer be packed, shipped or cancelled")
	assert.NotContains(t, html, "cancel it separately")

	props.Order.Status = domain.OrderStatusComplete
	assert.NotContains(t, renderPage(t, OrderShowContent(props)), "can no longer be packed", "it has already gone out")
}

func TestCancelDialog_SaysRefundComesFirst(t *testing.T) {
	id := uuid.New()
	html := renderPage(t, OrderShowContent(refundableProps(&id)))
	assert.Contains(t, html, "use Refund Order instead")
	assert.NotContains(t, html, "was paid, refund it separately")
}
