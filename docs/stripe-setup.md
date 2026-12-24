# Stripe Setup

One-time configuration that lives in the Stripe Dashboard, not in code. Run
through this checklist on a fresh Stripe account, or after rotating the API
keys onto a new account.

## API keys

Set these in the deploy environment (`.env` for local dev):

- `STRIPE_SECRET_KEY` — `sk_live_...` (production) or `sk_test_...` (dev)
- `STRIPE_WEBHOOK_SECRET` — `whsec_...` from the webhook endpoint below

## Webhook endpoint

Stripe Dashboard → Developers → Webhooks → Add endpoint.

- URL: `https://rockabillyroasting.com/webhooks/stripe`
- Events: whatever `app.WebhookService` handles (`HandlesStripeEvent` in
  `internal/app/webhooks.go`): `payment_intent.succeeded`,
  `payment_intent.payment_failed`, `payment_intent.canceled`,
  `charge.refunded`. Add events here as the service grows.
- Copy the signing secret into `STRIPE_WEBHOOK_SECRET`.

### How an event is handled

`POST /webhooks/stripe` (`internal/web/webhook.go`) verifies the signature,
then stores the event in `webhook_events` and enqueues a River job
(`stripe_webhook_event`) **in one transaction**, and answers 200. If that
transaction fails it answers 500 and Stripe resends. The handler does no
processing, so a 200 means "stored with a job", not "done".

The job (`jobs.StripeWebhookWorker` -> `app.WebhookService.ProcessStripeEvent`)
locks the event row, does the work, and marks the row processed in the same
transaction. A failure rolls the work back, writes the reason to
`failure_reason`/`failed_at` on the row, and River retries with backoff. An
event already processed is a no-op, so redelivery and River's at-least-once
are both safe. A retry that succeeds clears `failed_at`/`failure_reason`.

An event that is stuck (every attempt failed) is a row with `processed_at IS
NULL AND failed_at IS NOT NULL`. List them read-only with:

```sql
SELECT id, event_id, event_type, created_at, failed_at, failure_reason
FROM webhook_events
WHERE processed_at IS NULL
ORDER BY created_at;
```

Rows from before this change that failed were marked failed and never
replayed; they show up in that query too, and nothing replays them
automatically (an old event can have effects nobody wants now).

### Refunds

- `charge.refunded` moves an order to `refunded` only when the charge is fully
  refunded (`refunded` / `amount_refunded` vs `amount`). A partial refund
  leaves the order's status, payment status and fulfillment alone, writes an
  `order.partially_refunded` audit record with the amounts, and emails the
  customer that refund's amount.
- Which refund an event is for is found by running totals (see
  `resolveChargeRefund`): current API versions leave `refunds` off the charge
  in events, so the refunds are listed from Stripe, outside any transaction.
  Stripe lists newest first.
- Staff refunds (`OrderService.IssueRefund`) check `canRefundOrder` before
  calling Stripe. The refund email is queued under the Stripe refund id by both
  this path and the webhook; River's unique key on that id gives one email per
  refund whichever lands first (see `jobs.RefundConfirmationInsertOpts` for the
  retention caveat).

## Customer Portal (payment-method self-serve)

Customers update their saved payment method via Stripe's hosted Billing
Portal. The "Manage payment method" button on `/account/subscriptions` POSTs
to `/account/billing-portal`, which creates a portal session and 303s the
customer to Stripe. The portal does not work until you enable it once in the
dashboard.

Stripe Dashboard → Settings → Billing → Customer portal:

- **Functionality → Payment methods**: ✅ Allow customers to update their
  payment methods.
- **Functionality → Update payment method**: ✅ Default payment method —
  Allow customers to set a default payment method. (When a customer adds a
  new card, Stripe sets it as the default automatically; renewal charges the
  default.)
- **Business information**: Headline, privacy policy URL, terms URL.
- **Branding**: Stripe pulls from the account's brand settings (logo, accent
  color). Match the Rockabilly palette: rust `#B4351D` for accent.
- Save.

The portal needs to be active in **both** test mode and live mode if you
want to exercise it in dev. Toggle the test/live switch in the dashboard
and repeat the configuration in each.

### Why we don't auto-detach old cards

The portal lets customers add a card without removing the old one. We don't
care: renewal charges `customer.default_payment_method`, which Stripe keeps
pointed at the most recently added card. Old cards sit harmlessly in the
customer's account. If a webhook-driven detach-on-add ever becomes
necessary, listen for `payment_method.attached` and detach all other PMs on
that customer.

## Stripe Tax

If automatic tax calculation is enabled (`SetupFutureUsage` and
shipping-address-driven tax in `internal/platform/payments/stripe.go`), the
Stripe Tax product must be activated in the dashboard:

Stripe Dashboard → Tax → Get started → register the merchant's nexus state
(WA — Kennewick) and any other states with physical or economic nexus.

## Stripe Link

We do not opt out of Link. `ListPaymentMethods` returns Link methods
alongside cards, and the renewal path handles Link by reading
`default_payment_method` (type-agnostic). Don't reintroduce a `type=card`
filter — it broke renewals on 2026-04-25 and is the reason
`internal/app/renewal.go:pickRenewalPaymentMethod` exists.
