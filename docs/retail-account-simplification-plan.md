# Retail account portal: simplification plan

Written 2026-12-15 from a design critique of the retail account area. Customers
have said managing a subscription there is confusing. This is the brief for
the agent implementing the fixes.

The critique was done from templates and handlers, not a browser. Load the page
before and after each change (`run-rockabilly-roasting` skill; never run the
renewal scheduler against the local `rr` database).

## The problem in one paragraph

`/account/subscriptions` shows the system's model (subscriptions grouped into
derived "boxes") rather than answering the customer's question: what is coming,
when, and how do I change it? A customer with one coffee sees eight buttons,
two of them "skip" and two "pause", under a referral card, a payment button and
a help accordion. The card names a SKU but not the grind or size. Skip is three
different forms. Nothing confirms that an action worked.

## Read first

- `docs/subscriptions-module.md`, especially "The box", "Customer changes",
  "Decided, and not to be reopened" and "Deferred, on purpose".
- `internal/ui/storefront/account.templ` (subscriptions section, from
  `AccountSubscriptionsContent`), `account_subscription_manage.templ`,
  `account_subscription_box.go`, `account_subscription_manage.go`.
- `internal/web/account.go` (`handleAccountSubscriptions`),
  `subscription_skip.go`, `account_subscription_box.go`.
- The repo `CLAUDE.md` design context. This is storefront, so paper-and-ink,
  stamp shadows and brand voice apply. No emoji.

## Constraints

These are settled. Do not change them.

- Subscriptions stay separate rows grouped under a box. No merged card, no
  `subscription_items`. Everything below is presentation only.
- Skipping or pausing one subscription does not drag its box-mates.
- Swapping to a different coffee in one step stays deferred (add, then cancel).
- No service, store or migration changes are needed for PR 1 or PR 2. If you
  find you need one, stop and say so.
- Money copy stays explicit: keep "Nothing is charged today" and the dated
  resume confirmation.
- `TestAccountSubscriptions_HelpQuotesLabelsThePageUses` pins button labels to
  the help text through `subscriptionHelpLabels`. Any rename must update the
  list, the help copy and the tests together.
- Touched handlers follow the safety rules in `CLAUDE.md`: `r.PostFormValue`,
  no new `os.Getenv`, context logging.

## PR 1: show the subscription first, and say what it is

Template and handler-props work only.

### 1. Reorder the page

Current order: heading, referral card, Update payment method, separate-charges
notice, help accordion, boxes, paused rows.

New order: heading, separate-charges notice (if any), boxes, "Not shipping
right now" rows, payment line, help accordion, referral card.

- The payment control becomes a quiet line under the subscriptions, not a
  stamp button above them. Keep `hx-boost="false"` on its form and keep the
  label "Update payment method" (it is in `subscriptionHelpLabels`).
- Past-due cards keep their own prominent rust "Update payment method" button.
- The referral card moves to the bottom unchanged.

### 2. Make the card say what the customer is getting

In `accountSubscriptionCard`:

- Replace the `SKU …` line with `row.VariantLabel` ("Whole Bean · 12oz"). It is
  already populated in `handleAccountSubscriptions`. Drop the SKU from the
  customer view altogether.
- Replace "Qty 1 · $18.00 each" with a line total for the coffee, using
  `rowPrice` and `lineTotal`: "Monthly · 2 bags · $34.20 per shipment". Fall
  back to the current text when the price is missing.
- Remove the per-card "Next order ships <date>" block when the card sits
  inside a box: the box heading already says it. Keep the past-due, paused and
  cancelled status blocks as they are.

### 3. Show where it ships

- Add the ship-to address to the box heading: "Ships Dec 20 to 123 Main St,
  Spokane", with a small "Change address" link to `/account/addresses`.
- Paused rows show the same address line on the card.
- The handler must load the addresses with a customer-scoped read
  (`Get(ctx, tx, id, customerID)` shape) and pass them in props. One line of
  street and city is enough; never the full name and ZIP in the heading.

### 4. Collapse the box heading for a one-item box

When `len(box.Rows) == 1`:

- Do not render the box-level "Skip this shipment" or "Pause all". The card's
  own Skip and Pause do the same thing.
- Keep the heading text ("Ships <date> to <address>") and keep "Add a coffee",
  since adding is a box action.

When a box has two or more items, render it as today.

Check `BuildAccountSubscriptionsProps` still sets `CanSkip` / `CanPauseAll`
the same way; this is a render condition, not a rule change.

### 5. Tidy the card actions

- Order on an active card: Skip, Change, Pause, Cancel.
- Cancel is a quiet text link on every state (active, paused, past due). Today
  it is a rust-outlined button on active cards and grey text elsewhere.
- One dismiss word everywhere: "Never mind". Replace the lone "Nope".
- Action buttons get a 44px minimum touch height on small screens
  (`min-h-11`), without growing on desktop.

### 6. Land subscribers on their subscriptions

`GET /account/{$}` redirects to `/account/settings` today, a name and email
form.

- Redirect to `/account/subscriptions` when the customer has any subscription
  in any status, otherwise `/account/orders`.
- Reorder the account nav (desktop rail and mobile pills) to Subscriptions,
  Orders, Addresses, Settings, Security.
- The mobile pill says "Subscriptions", not "Subs".

### 7. Clean up the login page

In `account_login.templ`:

- Delete the Daily Grind migration notice. Its own comment says to remove it
  around 2026-09-24.
- The password-or-link explanation appears twice (under the heading and under
  the password field). Keep the one under the field; make the label "Password
  (optional)".

### PR 1 acceptance

- A customer with one active subscription sees, above the fold on a 390px
  screen: the coffee, grind and size, schedule, price per shipment, ship date
  and address, and four actions plus "Add a coffee".
- No SKU appears anywhere in the account area.
- Two-item boxes still show box-level skip and pause.
- Render tests cover: one-item box has no box-level skip or pause; variant
  label renders; referral card renders after the subscriptions; landing
  redirect for a subscriber and a non-subscriber.
- `mage check` passes.

## PR 2: one skip, and say when something worked

### 8. One-tap skip

Today the card's skip panel offers a count select and a date input, and the
box's skip asks for a date. Replace the first step with a single confirm.

Card:

- Button label: "Skip next shipment". Pressing it opens a confirm line that
  names the outcome: "Skip Dec 20? Your next one ships Jan 17. Nothing is
  charged for the one you skip." with "Yes, skip" and "Never mind".
- "Yes, skip" posts the existing form: `skip_mode=intervals`, `intervals=1`.
  No handler change.
- The date the confirm quotes must be the date the service will actually set.
  Find how `SkipSubscription` computes it and reuse that calculation for the
  preview; do not re-derive it in the template. If it is not reachable without
  a service change, drop the new date from the copy rather than guess it.
- Below the confirm, a "Pick a different date" link reveals the existing date
  form (`skip_mode=date`) with its current bounds and fine print. The "skip
  the next N" select goes away; the date form covers it.

Box (two or more items):

- "Skip this shipment" confirms with the default date already computed as
  `box.SkipDefault`: "Move all 3 to Jan 17?" The date input sits behind the
  same "Pick a different date" link.

Labels change here, so update `subscriptionHelpLabels`, the help copy and
their tests. Admin skip is out of scope and keeps both modes; do not remove
`intervals` parsing from `parseSkipForm`.

### 9. Warn before a skip splits a shipment

Skipping one coffee out of a multi-item box moves it to its own run, which the
separate-charges notice only reports afterwards.

- When a card sits in a box with other items, its skip confirm adds: "This one
  will ship on its own, apart from the rest. To move everything together, use
  Skip this shipment above."
- Mention a separate shipping charge only if you can tell from the row that
  one applies. `separateCharges` and the grandfathered-shipping and local
  delivery rules decide that; read them first and keep the copy true.

### 10. Confirm every action

Pause, resume, skip, undo skip, cancel, retry and the box actions all redirect
to `/account/subscriptions` with no message. Only Change says "Saved."

- Add a success message after each. First look for an existing storefront
  pattern (Settings renders `props.Success`; the layout has a toast region).
  Reuse it.
- If a query parameter carries the outcome, it must be a fixed key
  (`?done=skipped`) mapped server-side to fixed copy. Never render the
  parameter's text.
- Copy names the result and the next date where there is one: "Skipped. Next
  shipment Jan 17." "Paused. Nothing ships until you resume." "Cancelled."
- The message is announced to screen readers (`role="status"`).

### 11. Shrink the help accordion

Once the page explains itself, the accordion should need less. Trim it to what
the page cannot show: what cancel means (cannot be restarted), moving house,
swapping coffees (add, then cancel) and the contact address. Update the label
list and tests to match.

### PR 2 acceptance

- Skipping the next shipment takes two taps and no form fields.
- The date quoted before the skip equals the date shown after it.
- A skip that would split a box says so before the customer confirms.
- Every action ends with a visible, announced confirmation.
- Render tests cover the new confirm copy, the split warning (present in a
  two-item box, absent in a one-item box) and each success message.
- `mage check` passes.

## Out of scope

- One-step coffee swap, whole-box resume, combined skip email (all deferred in
  `docs/subscriptions-module.md`).
- Merging pause into skip, or pause with an automatic resume date.
- Admin subscription pages.
- Orders, Addresses and Security pages, beyond the nav reorder.

## Decided by Logan, 2026-12-15

- Non-subscribers land on Orders.
- The referral card stays on the subscriptions page (at the bottom, per item 1).

## Open question for Logan

This does not block the work.

- How many subscribers have more than one coffee? If it is few, a later pass
  could hide the box concept entirely for everyone else.

## Practical notes

- Run `templ generate` through the pinned version (`go run`), not the global
  CLI, which is too new. Never hand-edit `*_templ.go`.
- Tests that need Postgres use testcontainers; run them through
  `newgrp docker`. The storefront render tests do not need a database.
- Do not commit or push unless asked. Two PRs, small single-purpose commits.
