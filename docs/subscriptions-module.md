# Subscriptions

Standing orders: a customer subscribes to a coffee on a plan, and the shop
charges and ships it on a schedule until they stop. Retail only; wholesale has
no recurring orders. Ported from hiri-core's `docs/subscriptions-module.md` in
October 2026 with the multi-item signup, and edited for this shop: subscriptions
here are always on (there is no module toggle), and there are no made-to-order
recipes.

## 1. Why it exists

Coffee sells on repeat, and a customer who has to come back and check out every
month eventually does not. A subscription removes the checkout from every order
after the first.

The multi-item signup answers a specific complaint: a customer wanted three
coffees on subscription, checked out three times, and paid shipping three times.
On 2026-10-03 a subscriber trying to add a second coffee left two unpaid orders
behind. One signup now carries several items, and the items that renew together
ship together (§2, "The box").

## 2. The model

**A plan** (`subscription_plans`) is *how often* and *how much off*: an interval
in days (7, 14, 21, 30, 42, 60, 90 — never calendar months, so "every 30 days" means
one thing) and a discount percentage. It names no product. A customer can change
what they receive without changing their schedule, and the reverse.

**A subscription** (`subscriptions`) is one variant, one quantity, one plan and
one shipping address. One row per item; there is no subscription-items table. It
carries its schedule as `current_period_start`, `current_period_end` and
`next_order_at`, and its dunning state in `metadata`.

**A dead card** (`customer_dead_payment_methods`) is a card the bank refused
for good, recorded against the customer, because the card is theirs: every
renewal of any of their subscriptions avoids it. Never cleared — Stripe gives a
card added again a new id. Each subscription keeps its own latch ("not charging
this one until a new card"), attempt count and retry date.

**A renewal** is an ordinary order and an ordinary off-session PaymentIntent. No
Stripe Billing objects: the shop keeps control of retries, grace and dunning,
and customers migrated in with saved payment methods rather than Billing tokens
carried straight across. Each renewal order is linked to the subscriptions it
renewed through `subscription_orders`.

**A signup** is the first order. The subscribe flow pre-creates it at
PaymentIntent time, pending, with `subscription_signup` in its metadata and each
line's plan in that line's metadata. Payment success — the confirm endpoint or
the `payment_intent.succeeded` webhook, whichever lands first — activates it:
one subscription per line, all started from one clock reading, and one
confirmation email listing every item. A signup order written before lines
carried their plan names it at the order level instead; `legacySignupLine` reads
that for a one-line order, and can go once no such order's PaymentIntent can
still be paid.

**`orders.subscription_id`** names one subscription. An order that started or
renewed several — a signup of several items, any batched renewal — leaves it
null and is found through `subscription_orders`. Every reader that asks "which
subscriptions is this order" goes through both: the admin order page
(`orderSubscriptionIDs`) and the dashboard's subscription revenue
(`SumOrderRevenue`).

### The box

A **box** is the customer's active and past-due subscriptions that share a
shipping address and the **same `next_order_at` instant**. It is derived every
time it is needed (`domain.GroupIntoBoxes`) and never stored — no `box_id`, no
group table.

This is not the "open box" of `CheckoutService.OpenShipmentTo`, which is a paid,
unpacked order a new one can be packed with (see `CLAUDE-backend.md`, *A signup
order packed with an open order ships free*). In customer-facing copy "box"
means this one only.

- **Keyed on the instant, not the day.** The renewal scheduler takes everything
  due at a run and groups it by customer and address, and every `next_order_at`
  is snapped to the renewal anchor, so "renews in one run" is "same instant".
  Two subscriptions can share a calendar day and not a run — after
  `RENEWAL_ANCHOR_HOUR` changes, existing rows keep the old hour — and those
  ship as two orders. The account page labels a box by its day in the
  merchant's zone, and shows two boxes on one day as two.
- **Not a table**, because nothing about a box needs remembering. It is exactly
  what the scheduler will batch, read off the rows the scheduler reads. A stored
  group would be a second answer that could disagree with the first. Existing
  single-item subscriptions placed on one day already renew as one order, and
  show as one box from the first deploy; nothing was backfilled.
- **Skip does not drag.** Skipping or pausing one subscription leaves its
  box-mates where they are; it simply moves to another box. The customer is told
  what separate days cost (below) and offered a whole-box action instead. The
  card's skip confirm says so before the skip, too, when the box holds others.
  A one-item box shows no whole-box skip or pause: the card's own do the same.
- **Whole-box skip is by date only.** Skipping a number of shipments walks each
  member's own cadence, so a weekly and a four-weekly that coincide today would
  land on different days — the box split by the action meant to keep it whole.
  One restart day keeps them together. `SubscriptionService.SkipBox`.
- **Whole-box actions are all or nothing.** Every member is checked before any
  is written; one past-due member (an unpaid charge to settle first) refuses the
  whole skip or pause.
- **Same plan, same box; different plans, different boxes.** Lines of one signup
  on one plan start in one box. On different plans they are in different boxes
  from the start — only the signup order ships them together.
- **Local delivery.** A box's members share an address and a customer, so they
  share the local-fulfillment preference. `RenewBatch` writes one order and
  resolves its method once (`renewalCharges`), so a box at a local address
  renews as one delivery, never as one delivery and one parcel.

Two places the box and the scheduler disagree, accepted:

- **A latched member** — one not being charged because only dead cards are on
  file — is routed to a solo renewal and dropped from any batch; its solo
  renewal is what lifts the latch. The page shows it inside its box,
  marked as shipping and charged separately, and counts it as a separate
  shipment for the notice.
- **A backlog** (a worker outage) makes everything overdue due at one run, so
  two boxes can ship as one order. The page then over-states the shipping; the
  customer is charged less than it says, never more.

A declined batch runs **one dunning ladder per member** — each keeps its own
attempt count and retry date — but **one email per failed charge**: the
past-due notice and the ended mail name every member they cover
(`recordRenewalFailures`). Members on different attempts, rare, mail apart,
because the notice's stage and end date differ. The notice's one-click card
link names the first member, but it opens while any of the customer's
subscriptions is past due: the form changes the customer's card, so pausing
that one member must not lock the rest of the box out (`pastDueForCard`,
`update_card_box_test.go`).

**The two notices.** The signup page, when its lines are on more than one plan:
"Mixed schedules: it all ships together this first time — after that, each
schedule rides out on its own day, with its own shipping." A single-plan signup
gets no notice. The account page, when one address has more than one shipment
coming: "These go out on different days — each shipment carries its own
shipping charge", adding "Skip one to line them up" only when the items share a
plan — a weekly and a monthly drift apart again whatever day they are moved to.

### Customer changes

From the account page a customer can change a subscription and add a coffee to
a box (`SubscriptionService.EditSubscription`, `AddToBox`). Nothing is charged
when they do: a renewal prices from the row as it stands, so every change
simply arrives with the next shipment, and one email says what changed.

- **What can change.** Quantity (1–10), the variant (another of the same
  coffee — a grind or a size — whose own price then applies), and the plan.
  A different coffee altogether is add, then cancel. Offered only for active
  and paused subscriptions; a past-due one has a charge to settle first.
- **A plan change keeps the booked shipment.** The next shipment goes out on
  its date and the new interval counts from there. Staff `ChangePlan`
  recomputes the date from the period start instead, which can land in the
  past and charge at the next run; a customer must not get a charge they did
  not see coming. A member that changes plan leaves its box after that
  shipment, as a skip would.
- **An added coffee joins the box's next renewal.** A new subscription at the
  box's address and instant, its first period running from now to that
  renewal. Not prorated: it is charged when it ships, like everything else in
  the box. It inherits grandfathered shipping only when every member has it,
  because `RenewBatch` waives shipping only when all members are grandfathered.
- **Never during a renewal.** Both read under a row lock (`LockForCustomer`,
  `LockBox`). A renewal claims before it reads, and its claim is an UPDATE, so
  the two serialise: the change sees the claim and is refused
  (`ErrSubscriptionRenewing`, "try again in a few minutes"), or the renewal
  waits and reads the change. An active subscription or box that is already
  due is refused too, claimed or not: an added coffee would miss the batch and
  ship alone, and an edit could land between a renewal that timed out at
  Stripe and its retry, which charges under the same idempotency key. The key
  does not cover the amount, so every retry would fail as a reused key with
  different parameters, the card charged once and no order written. A paused
  subscription is not renewed, so a stale `next_order_at` does not hold it.
- **The email carries what changed.** The job holds the old and new values
  captured at the change, so a second change a moment later cannot rewrite
  the was/now rows of the first email. The coffee's name and the next ship
  date are read when it sends. A paused subscription's email says the change
  ships when they resume rather than quoting its `next_order_at`, which
  pausing leaves where it was.

## 3. Rules worth knowing before changing anything

- **The plan discount is a property of the line.** `OrderLine.PlanDiscountPct`,
  declared by the caller because the subscription does not exist yet when the
  signup is priced. `TestPriceLines_DiscountsEachLineByItsOwnPlan`.
- **A subscription prices from the base.** Every `PriceLines` and `PlaceOrder`
  call on the subscribe path passes `BasePrice: true`, because `RenewalService`
  charges `GetBasePrice` less the plan discount whatever price list the
  customer is on; a signup resolved through the list would charge the first box
  one number and every box after it another. It also makes the cart's volume
  rungs irrelevant, so a box holding one variant on two plans prices both lines
  the same way the cart would.
  `TestPriceLines_ASubscriptionPricesFromTheBaseLikeItsRenewals`,
  `TestSubscribePaymentIntent_ACustomerOnAPriceListIsChargedBaseLessEachLinesPlan`.
- **One price computation.** The subscribe page, the payment intent and
  `PlaceOrder` all price through `CheckoutService.PriceLines`. Because a
  subscription prices from the base, the page needs no customer: a signed-out
  visitor is quoted what they will be charged.
  `TestSubscribePage_PricesMatchThePaymentIntentForTheSameCustomer`.
- **Shipping once per signup and once per renewal order**, and nothing for a
  signup packed with an open order.
  `TestSubscribePaymentIntent_TwoItemsShipForOneShippingCharge`,
  `TestSubscribePaymentIntent_ASecondSignupRidesWithAnOpenOrder`,
  `TestRenewBatch_OneSignupRenewsAsOneOrderWithOneShippingCharge`.
- **Activation is all or nothing.** Every line's plan is read before any
  subscription is written, and the whole signup is one transaction.
- **Never assume line order, and match on the whole key.** Order lines come
  back sorted by a random UUID. Match a line on everything that makes it one
  line — plan and variant, the key signup lines are merged on. One variant can
  be in a box on two plans at two prices; matched by variant alone, both prices
  land on one line. `TestSubscribePaymentIntent_EachPricedLineNamesItsPlan`.
- **A renewal claims its subscriptions.** `renewal_claimed_at` (migration 090)
  is taken, all or nothing, before phase 1 and released after phase 3; a second
  entrant gets `ErrRenewalInFlight` and River retries it. Under the claim, an
  active subscription that is not due has already been renewed and is refused
  (`ErrRenewalNotDue`) or dropped from a batch. This is what stops a Retry
  double-charging a batch member. `internal/app/renewal_claim_test.go`.
- **A renewal's charge carries an idempotency key** of its subscriptions, their
  period ends, their dunning attempts and a generation every refund moves on
  (`renewalIdempotencyKey`). A retry
  after a timeout gets Stripe's first answer rather than a second charge; a
  retry after a recorded decline is a fresh attempt. Only a card decline moves
  the ladder — an outage is retried. `renewal_idempotency_test.go`.
- **A charge is written down before its order.** The intent id goes on the
  renewed subscriptions (`renewal_payment_intent_id`) the moment Stripe
  answers, and the order's transaction clears it. A retry finishes a charge on
  record rather than making another, or refunds it if the subscription is no
  longer to be renewed; the writes after a charge run detached from the job's
  deadline. `renewal_orphan_test.go`.
- **A subscription that changes during its charge is refunded, not renewed.**
  The period advance only touches a subscription still active or past due and
  still on the schedule the renewal read; one cancelled, paused or skipped while
  Stripe was charging rolls the write back and its charge is refunded.
  `renewal_status_recheck_test.go`, `renewal_skip_during_charge_test.go`.
- **A status change only moves from the status it read.** `UpdateStatus` takes
  the status the caller read and changes nothing if it has moved, so of two
  changes at once — Resume in one tab, Cancel in another — the first stands and
  the second gets `ErrSubscriptionChanged` (409; on the boosted account forms,
  a toast saying "take another look", with the card left as it was). The
  dunning writes (`SetDunningRetry`, `ExpireForDunning`) only touch a
  subscription still active or past due, so a decline never revives one the
  customer cancelled during the charge. `subscription_status_race_test.go`.
- **A renewal more than one interval behind restarts the schedule.** On time,
  however late the anchor ran it, the new period starts at the old end, so the
  schedule never drifts. More than a whole interval behind — dunning recovered,
  a worker outage — it starts from the renewal window
  the run is in: charged once, next due one interval out, missed periods not
  billed and recorded as `periods_skipped`. The window, not the clock, so a
  recovered member lands on the same next instant as its on-time box-mates.
  `renewal_missed_periods_test.go`.
- **Renewal insert options are one function.** `jobs.RenewalInsertOpts`, never
  a literal: options that differ hash to different unique keys and deduplicate
  against nothing.
- **The anchor is forward-only and merchant-local.** Every `next_order_at` is
  snapped to `RENEWAL_ANCHOR_HOUR` in the merchant's zone, so renewals land
  pre-dawn and a box is one instant. Resume places the next order at the next
  anchor, never a fresh interval out. `TestAnchorRenewalTimeAcrossDST`.
- **The dunning ladder** retries on a fixed schedule with a one-click card link.
  A permanently declined card is never charged again, by any of the
  customer's subscriptions, solo or batched; the ladder walks on without
  Stripe and releases only when a different card appears.
  `renewal_dunning_test.go`, `renewal_customer_dead_card_test.go`.

## 4. What happens when the catalog moves under it

- **An archived variant or a deactivated plan** stops new signups and leaves
  existing subscriptions renewing. A signup already paid for still activates.
- **An archived product with a follow-on** moves its subscribers. The terms
  promise seasonal subscribers "a similar roast" when theirs runs out; staff
  pick that coffee as the product's follow-on (`products.follow_on_product_id`,
  the Details tab). Archiving then queues `seasonal_follow_on`, in the archive's
  transaction, which moves every live subscription (active, paused, past due
  once it is no longer past due)
  to the follow-on's variant with the same options, compared by option name
  and value without case: same grind, same size. Schedule, quantity and plan
  stay; the follow-on's own price applies from the next renewal. Each move is
  its own transaction with its `email:subscription_changed` job (`FollowOn`),
  audited as a variant change with `seasonal_follow_on` in its metadata.
  - **Archiving checks first.** A seasonal coffee (the `is-seasonal`
    attribute) with live subscribers and no follow-on is refused, and so is a
    follow-on that is not active and open to subscriptions or lacks a grind
    and size someone is on; the refusal names the variants. A year-round coffee
    archives as before, its subscribers renewing on.
  - **A charge that may be in flight waits.** As with a customer edit: a
    renewal's claim, a charge without its order, an active subscription that is
    due, or any past-due one holds the move, and the job snoozes 30 minutes and
    tries again. Past due is held whatever its date: a Retry charges early, and
    one that timed out leaves no claim and `next_order_at` in the future while
    River waits to resend the same idempotency key, which a new price would
    break. It moves once dunning recovers it, or never if dunning ends it. A due
    active one ships the seasonal coffee once more.
  - **Seasonal only.** A follow-on can be set only on a coffee marked
    seasonal, and acts only while it is: the email says the coffee sold out
    for the season, as the terms promise. Unmarking it stops the move.
  - **One subscriber the follow-on can't take** (it lost a grind, or was
    archived, since) fails the job after the others have moved; River
    retries it.
  - **Putting the coffee back on sale stops the move.** The job re-reads the
    product; an unarchived product, or one whose follow-on was cleared, moves
    no one. The job is unique while queued or running, not once finished, so
    archiving again next season moves that season's subscribers.
  - **Archiving a variant** does not move anyone; only archiving the product.
- **A price change** reaches the next renewal: renewals price from the base
  price at the time, less the plan's discount.
- **A wholesale-only variant** is never offered by the `/subscribe` picker,
  which lists the retail channel's variants of subscribable products.
- **Past orders** keep what they were charged; line prices are copied onto the
  order.

## 5. How it plugs in

| Core service | Question it asks |
|---|---|
| `CheckoutService.PriceLines` | what a signup line costs, at its plan's discount, from the base |
| `CheckoutService.PlaceOrder` | writes the signup order and each line's plan |
| `CheckoutService.OpenShipmentTo` | whether the signup can be packed with an open order |
| `SubscriptionService.ActivateFromSignupOrder` | turns a paid signup into subscriptions |
| `RenewalService.RenewSubscription` / `RenewBatch` | charges and places a renewal |
| `jobs.RenewalSchedulerWorker` | what is due, grouped by customer and address |

## Known risks, not fixed by the port

hiri-core's review of its renewal code found these, and this shop's renewal
code is the same code. The Retry double charge, the charge with no order, the
missed periods billed back to back (all above) and the swallowed failure writes
were fixed here; these remain.

- A box can split after a spring-forward DST change. A period end on the anchor
  hour (a resume, or a renewal that restarted a missed schedule) is advanced in
  UTC; across spring-forward the next renewal falls a day after its box-mates',
  and one box ships as two orders.
- A declined batch runs one dunning ladder per member, though it sends one
  email per failed charge.
- Dunning state lives in `metadata` rather than in columns.

## Decided, and not to be reopened without reading why

- One variant per subscription row; no `subscription_items` table.
- Subscriptions from one signup are separate rows on the account page, grouped
  under a box heading; no merged card.
- A box is one renewal run at one address, derived, never stored.
- Skipping or pausing one subscription does not drag its box-mates.
- Lines are assembled on the `/subscribe` page; the URL carries them, so
  Stripe's redirect lands back on the same box. No subscription cart table: it
  would need expiry and a migration for what the URL already does. The product
  page's subscribe button starts a fresh one-line box.
- At most 10 lines per signup and 1 to 10 of each, checked after duplicates are
  merged; over the cap is refused, never clamped.

## Deferred, on purpose

- **"Add to my next box" from the product page.** The account page's Add a
  coffee does it from the box, charged when it ships with no prorating (§2,
  "Customer changes"); a product-page button is the open part.
- **Swapping to a different coffee in one step.** Add the new one, cancel the
  old.
- **Whole-box resume.** Paused subscriptions have no box. Rows resumed the same
  day land on the same run anyway.
- **One combined skip email per box.** Per-member emails are correct, just
  chatty.
- **One dunning ladder per customer.** Decided against: each subscription
  keeps its own, because subscriptions at different addresses fail on
  different days, and merging them would move end dates customers have
  already been sent.
- **Admin list grouping by box.**
- **Staff creating a subscription** from the admin. Still not possible.
