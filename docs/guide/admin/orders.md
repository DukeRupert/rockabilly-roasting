# Orders -- Admin Guide

This guide covers how to view, manage, and act on customer orders in the admin panel.

## Order List Page

Navigate to **Orders** in the admin sidebar (`/admin/orders`).

The Orders page is the record-and-lookup surface for **every** order: search it, scan totals and payment state, and manage the order lifecycle. The physical pack-and-ship work lives on the separate [Fulfillment](fulfillment.md) page — including buying shipping labels in bulk. An order can legitimately appear on both pages at once; that's by design (one tracks billing/lifecycle, the other tracks the warehouse).

### Columns

The order table displays:

| Column | Description |
|--------|-------------|
| **Order** | Order number (e.g., `RR-10042`), a **Wholesale** tag for B2B accounts, and the customer's name and email. Click anywhere in the row to open the order detail page. |
| **State** | A single status badge. For cancelled, refunded, on-hold, and pending orders it shows the **order status**; otherwise it shows the **fulfillment status** (the actionable signal). A red **Label failed** badge appears if the most recent label purchase failed. |
| **Shipping** | Shipping method: Pickup, Local Delivery, or Shipped. Hidden below large screens. |
| **Total** | Order total plus a payment-status chip (paid, awaiting, refunded, etc.). |
| **Placed** | Relative date the order was placed ("Today 3:04 PM", "Yesterday", "3d ago"). Non-terminal orders sitting 48h+ turn rust with a flag on the row's leading edge. Hidden on small screens. |

### Filtering

Use the tab bar above the table to filter orders into workflow buckets (these group several raw statuses, they are not one-tab-per-status). Each tab shows a live count, and the active tab is "stamped" (ink border + offset shadow) rather than underlined.

- **Open** (default) -- orders that need attention: confirmed or processing, excluding unconfirmed intents
- **On hold** -- orders manually paused (stock issue, customer request)
- **Shipped** -- completed orders
- **Archive** -- cancelled or refunded orders
- **All** -- every order regardless of status

Filters and search are preserved across page navigation.

### Search

The search box (to the right of the tabs on desktop, above them on mobile) accepts order numbers, customer names, or email addresses. Results appear as you type (debounced 300ms). The search query is preserved when switching tabs.

### Bulk Actions

Tick the checkboxes on one or more rows (or the header checkbox to select the whole page) and an action bar slides in:

- **Print invoices** -- opens a print-ready invoice for each selected order in a new tab.

Buying shipping labels in bulk is **not** here — it lives on the [Fulfillment](fulfillment.md) page, grouped by shipping method. The Orders bulk bar is for documents and lookup only.

### Pagination

Orders display 25 per page. Use the Previous/Next links at the bottom to navigate. The current range (e.g., "1--25 of 142") is shown between the pagination buttons.

---

## Order Detail Page

Click any order number to open its detail view (`/admin/orders/{id}`).

### Header

Shows the order number, date placed, and a status badge if the order is cancelled or refunded. Action links appear in the top-right:

- **Print Invoice** -- opens a printable invoice in a new tab
- **Packing Slip** -- opens a printable packing slip in a new tab
- **Back to orders** -- returns to the order list

### Progress Bar

A three-step progress indicator tracks the order lifecycle:

1. **Paid** -- payment has been captured
2. **Fulfilled** -- items have been packed
3. **Shipped** -- order has been handed to the carrier

Completed steps show a red checkmark. The progress bar is hidden for cancelled and refunded orders.

### Action Buttons

The detail page has a "Guided actions" block; which buttons appear depends on the order's state and shipping method. The shipping/fulfillment verbs are documented in full in the [Fulfillment guide](fulfillment.md) — this is the summary.

| Button | When it appears | What it does |
|--------|----------------|--------------|
| **Fulfill Order** | Payment captured, fulfillment is "unfulfilled", order not cancelled/refunded | Marks the order fulfilled and changes order status to "processing" |
| **Buy Label** / **Retry Buy Label** | Carrier ("Shipped") order, payment captured, no existing shipment/in-flight attempt | Pick a USPS service and enqueue a label-purchase job (no dimensions form; see Fulfillment guide). "Retry" shows after a failed attempt |
| **Mark Shipped** | Carrier order, fulfillment is "fulfilled", not cancelled/refunded | Marks the order shipped and changes order status to "complete" |
| **Mark Ready for Pickup** | Pickup order, unfulfilled or fulfilled | Sets fulfillment to "ready for pickup" and emails the customer |
| **Mark Picked Up** | Pickup order already marked ready for pickup | Records the customer collected the order |
| **Out for Local Delivery** | Local-delivery order, unfulfilled or fulfilled | Marks out for delivery and emails the customer |
| **Revert Fulfillment** / **Revert Shipment** | After the corresponding transition | Steps the order back one stage when a transition was applied in error |
| **Cancel Order** | Order status is "pending" or "confirmed" | Cancels the order (confirmation dialog appears first) |
| **Refund Order** | Order status is "confirmed" or "complete" AND payment is "captured" | Refunds the order (confirmation dialog appears first) |

### Info Cards

Three summary cards appear below the actions:

- **Total** -- the order total
- **Customer** -- customer name (links to their admin profile) and email
- **Ship to** -- the shipping address including company name and second line if present

### Shipping and Delivery Details

If applicable, a card shows:

- **Shipping method** (Pickup, Local Delivery, or Shipped)
- **Requested delivery date** (for wholesale/B2B orders)
- **PO number** (customer purchase order reference)

### Stripe Payment Intent

If the order was paid through Stripe, the Payment Intent ID is displayed in a muted info bar. Use this ID to look up the payment in the Stripe Dashboard.

### Line Items Table

Lists every item in the order:

| Column | Description |
|--------|-------------|
| **Product** | Product title |
| **SKU** | Variant SKU |
| **Qty** | Quantity ordered |
| **Unit Price** | Price per unit |
| **Total** | Line item total |

### Order Totals

A summary section breaks down:

- Subtotal
- Discounts (if any, shown as a negative amount)
- Shipping
- Tax
- **Total** (bold, separated by a divider)

### Adjustments

If the order has adjustments (e.g., manual price changes, coupon credits), they appear in a separate table showing the label, type, and amount.

### Notes

Customer-provided order notes are displayed at the bottom of the page if present.

---

## Order Statuses

Orders progress through a defined lifecycle. Not all transitions are available from every status.

| Status | Meaning |
|--------|---------|
| **pending** | Order placed, awaiting payment confirmation |
| **confirmed** | Payment confirmed, ready for fulfillment |
| **processing** | Order is being packed/fulfilled |
| **on_hold** | Order paused -- requires staff attention. This is a manually-set status for exceptional situations (e.g., stock issues, customer requests). There are no automated transitions into or out of this status. |
| **complete** | Order shipped and delivered |
| **cancelled** | Order cancelled before completion |
| **refunded** | Payment returned to the customer |

### Valid Transitions

- `pending` -> `confirmed` (automatic on payment capture)
- `pending` -> `cancelled` (manual)
- `confirmed` -> `processing` (triggered by "Fulfill Order")
- `confirmed` -> `cancelled` (manual)
- `confirmed` -> `refunded` (manual, requires payment captured)
- `processing` -> `complete` (triggered by "Mark Shipped")
- `complete` -> `refunded` (manual, requires payment captured)

Cancelled and refunded are terminal states. Once an order reaches either, no further status changes are possible through the admin UI.

---

## Payment Statuses

| Status | Meaning |
|--------|---------|
| **awaiting** | No payment activity yet |
| **authorized** | Payment authorized but not yet captured |
| **captured** | Payment successfully collected |
| **partial** | Partial payment received |
| **refunded** | Full refund issued |
| **failed** | Payment attempt failed |
| **voided** | Authorization voided before capture |
| **pending_invoice** | Invoice created but not yet sent (B2B) |
| **invoiced** | Invoice sent to customer (B2B) |
| **partially_paid** | Partial invoice payment received (B2B) |
| **overdue** | Invoice past due (B2B) |

---

## Entering an Order for a Customer

Use this when a customer orders by phone, by email or in person. Admin and support staff can enter orders.

1. On **Orders**, click **+ New order**.
2. Search for the customer by name, cafe or email and pick them. If they are not on file, click **Start an order for a new customer** and fill in their email and name. They are added as a retail customer when you save.
3. For an approved wholesale account, choose **Retail** or **Wholesale** at the top. Wholesale is the default. Switching starts the form again, because the two sell different sizes at different prices.
4. Pick each item and a quantity. Leave **Unit price** blank to charge the usual price (the shop price, or the account's price list with volume breaks), or type your own.
5. Choose **Ship it**, **Pickup at the shop** or **Local delivery**, and an address. Local delivery needs a local ZIP code. For pickup you can choose **No address needed**.
6. Check **Shipping**, **Discount** and **Tax**. Blank shipping and tax are worked out for you. Wholesale shipping is $0 unless you type an amount. Wholesale orders have no discount or tax box: lower the item prices instead.
7. Under **Payment**, say whether it is already paid. This only records it. No card is charged. If the customer paid in Stripe, paste the payment ID (`pi_…`).
8. Click **Review order**, check the totals, then click **Save order**. Tick **Email the customer an order confirmation** first if they should get one. It is off by default.

An unpaid wholesale order waits to be invoiced, like one from the portal. An unpaid retail order shows **Awaiting** until someone clicks **Mark as Paid** on it.

The **Order note** prints on the packing slip, so the customer sees it.

---

## Editing an Unpaid Order

Use this when an order has the wrong coffee, size, grind, quantity or price, or needs different shipping.

### When it is allowed

An **Edit order** button appears beside the **Line items** heading on:

- a wholesale order that has not been invoiced and carries no discount, and
- a retail order that staff entered and nobody has paid yet.

Either way it must not be packed, cancelled or refunded. Otherwise a short note under the heading says why. Once an order is invoiced, change the invoice in QuickBooks instead. Retail orders from the website are paid by card at checkout, so they can't be edited here; the **Grind / option** dropdown still swaps a grind at the same price.

### How to edit

1. Open the order and click **Edit order**.
2. For each line, pick a size and grind, change the quantity, type a **Unit price**, or tick **Remove**.
3. To add a coffee, pick it in the **Add a line** row and enter a quantity. **+ Add another line** gives you more rows. The list shows only what this customer can order, at their price.
4. Change **Shipping**, or on a retail order **Discount**, if needed. Blank keeps the current amount.
5. Click **Review changes**. Nothing is saved yet. The review shows each line as Changed, Added, Removed or No change, what it was before, and the new total next to the old one. If a wholesale line is below a coffee's minimum, a note says so; you can still save.
6. Tick **Email … the updated order** if the customer should be told. It is off by default.
7. Click **Save**. The button shows the new total.

If you change anything after reviewing, or someone else changes the order first, Save refuses and shows a fresh review to check.

### What happens

- Changed and added lines with no typed price are charged at what the customer pays today. Lines you didn't touch keep the price they were sold at. If you change the quantity on a line with a special price, type the price again.
- Tax is recalculated, even if it was typed in when the order was entered.
- Dealer's choice picks on a changed line are cleared, so pick them again.
- If ticked, the customer gets an "Order updated" email with the order as it now stands. It says it replaces the earlier confirmation.
- When a wholesale order is invoiced, QuickBooks bills the new total.
- The order's activity feed shows "Order edited", with every line's before and after recorded in the audit log.

---

## Correcting the Ship-To Address

Use this when the address on an order is wrong: a typo spotted while packing, or a customer who wrote in with a fix.

### When it is allowed

The **Edit address** link appears under the address in the **Ship to** card while the order is still in the shop. That includes orders already marked fulfilled (packed). It is replaced by a short "Address locked" note saying why once:

- a shipping label has been bought (refund the label first, then edit),
- the order is a stop on an open delivery route (take it off the route first),
- the order has shipped or been delivered, or is complete, cancelled or refunded.

### How to edit

1. Open the order and click **Edit address** in the **Ship to** card.
2. Fix the fields. The ZIP must be 5 digits, or ZIP+4 with a hyphen.
3. If the customer has subscriptions that ship to the same address, a box offers to move them too. It is ticked by default; untick it if only this order should change.
4. Click **Save address**.

### What happens

- The corrected address is saved to the customer's address book and the order points at it. Past orders keep the address they shipped to.
- Ticked subscriptions renew to the new address from now on.
- The billing address, shipping charge and tax are **not** recalculated. If the correction changes what shipping or tax should have been, refund the difference separately.
- The customer is not emailed.
- The order's activity feed shows "Ship-to address changed", and each moved subscription records the change too.

---

## Cancelling an Order

### When cancellation is allowed

An order can only be cancelled when its status is **pending** or **confirmed**. Once an order has moved to processing, complete, or any terminal state, cancellation is no longer available.

### How to cancel

1. Open the order detail page.
2. Click **Cancel Order** (appears only when cancellation is allowed).
3. Confirm in the dialog that appears.
4. The order status changes to "cancelled" and a success toast appears.

### What happens

- The order status is set to `cancelled`.
- An audit record is created with the staff member's identity.
- The progress bar is hidden on the detail page.
- No further fulfillment or shipping actions are available.

Cancellation does **not** issue a refund. If the order was paid, use **Refund Order** instead: it takes the order out of the fulfillment queue too. Once an order is cancelled, it can only be refunded in the Stripe Dashboard.

---

## Refunding an Order

### When refund is allowed

An order can be refunded when:

- The order status is **confirmed** or **complete**, AND
- The payment status is **captured**

Orders that are pending, cancelled, already refunded, or not yet paid cannot be refunded through this action.

### How to refund

1. Open the order detail page.
2. Click **Refund Order** (appears only when refund is allowed).
3. Check the amount in the dialog that appears, then confirm.
4. Stripe sends the money back to the customer's card.
5. The order status changes to "refunded" and the payment status changes to "refunded".

### What happens

- The order status is set to `refunded`.
- The payment status is set to `refunded`.
- The customer is emailed a refund confirmation.
- An audit record is created.
- The progress bar is hidden on the detail page.
- The order leaves the fulfillment queue and can no longer be packed, shipped or cancelled.
- Any shipping label already bought stays bought. Refund it separately from the shipment.

**Partial refunds:** "Refund Order" sends back everything that has not been refunded yet, so you do not need to refund in Stripe first. To refund only part of an order, do it in the **Stripe Dashboard**. The order stays paid, the partial refund appears in its activity, and the customer is emailed the amount. If you use "Refund Order" later, the dialog shows only what is left.

---

## Packing Slips

Packing slips are printable documents included with shipped orders.

### How to print a packing slip

1. Open the order detail page.
2. Click the **Packing Slip** button in the top-right header area.
3. A new browser tab opens with the packing slip, and the print dialog appears automatically.

### What the packing slip contains

- Company name and order number/date in the header
- **Ship To** address
- **Customer** name and email
- Line items table with product name, SKU, quantity, unit price, and total
- Order totals breakdown (subtotal, discounts, shipping, tax, total)
- Order notes (if any)

The packing slip uses a clean, print-optimized layout with no color or branding elements beyond the company name.
