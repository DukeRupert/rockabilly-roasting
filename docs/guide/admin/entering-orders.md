# Entering and Editing Orders

When a customer calls, emails or stops by, you can type the order in yourself. If an order is wrong and nobody has paid for it yet, you can fix it.

- [Enter an order for a customer](#enter-an-order-for-a-customer)
- [Record the payment later](#record-the-payment-later)
- [Edit an unpaid order](#edit-an-unpaid-order)
- [Which orders can be edited](#which-orders-can-be-edited)
- [Common questions](#common-questions)
- [Who can do this](#who-can-do-this)

## Enter an order for a customer

1. Go to [Orders](/admin/orders) and click **+ New order**.
2. **Find the customer.** Search by name, cafe or email and pick them. If they're new, click **Start an order for a new customer** and enter their email and name. They're added as a retail customer when you save.
3. **Choose Retail or Wholesale** if you see the choice. Only approved wholesale accounts have it, and it starts on Wholesale. Choose before you add items, because switching clears the form.
4. **Add the items.** Pick each one and enter a quantity. Leave **Unit price** blank to charge the usual price, or type your own.
5. **Choose how it gets there:** ship it, pickup at the shop, or local delivery. Then pick a saved address or enter a new one. For pickup you can choose **No address needed**.
6. **Check shipping and payment.** The table below says what a blank box means.
7. Click **Review order** and check the total. Nothing is saved yet.
8. To email the customer a confirmation, tick the box. It's off unless you tick it.
9. Click **Save order**.

| Box | Retail, left blank | Wholesale, left blank |
|---|---|---|
| **Unit price** | The shop price | The account's price list, with volume breaks |
| **Shipping** | The usual rate | No charge |
| **Discount** | None | Not offered. Lower the item prices instead |
| **Tax** | Worked out for you | Always worked out for you |

Saving never charges a card. **Already paid** only records that you have the money. If the customer paid in Stripe, paste the payment ID, which starts with `pi_`.

The **Order note** prints on the packing slip, so write it for the customer to read.

## Record the payment later

An unpaid retail order shows **Awaiting**. When the money arrives, open the order and click **Mark as Paid**. The customer isn't emailed.

An unpaid wholesale order waits to be invoiced, the same as one placed in the wholesale portal.

If the order is being shipped, mark it paid before you try to buy a label. Labels are only offered on paid orders.

## Edit an unpaid order

1. Open the order and click **Edit order**, beside **Line items**.
2. Change what you need: size or grind, quantity, unit price or shipping. Retail orders also have a discount box.
3. To take a line off, tick **Remove**. To add one, use the **Add a line** row.
4. Click **Review changes**. You'll see what changed, and the old and new totals.
5. To email the customer the updated order, tick the box. It's off unless you tick it.
6. Click **Save**.

Lines you don't touch keep their price. If you change a line and leave its price blank, it goes to today's usual price. **If you gave a special price, type it again when you change that line.**

Tax is worked out again each time you save an edit, even if you typed it in yourself at first.

## Which orders can be edited

| Order | Can you edit it? |
|---|---|
| Wholesale, not invoiced yet | Yes |
| Retail you typed in, not paid yet | Yes |
| Retail from the website, not paid yet | No. The customer's card payment is already set up for the old total |
| Paid | No. It would mean charging or refunding the customer |
| Invoiced | No. Change the invoice in QuickBooks |
| Packed | No. Use **Revert Fulfillment** first if the bags have to change |
| Wholesale with a discount on it | No |
| Cancelled or refunded | No |

If a wholesale order, or one you typed in, can't be edited, a note under **Line items** says why.

## Common questions

**Why can't I give a wholesale customer a discount?**
The QuickBooks invoice can't show one, so they'd be billed the full amount. Type a lower unit price instead.

**It says I'm below the wholesale minimum. Can I still save?**
Yes. It's a reminder, not a block.

**It says something changed since I reviewed the order.**
You changed a box after reviewing, or a price changed in the meantime. Check the new total and save again.

**I clicked Save twice. Did I make two orders?**
No. The second click takes you to the order you already saved.

**Why can't I choose local delivery?**
The address has to be in a local ZIP code, and local delivery has to be turned on in [Settings](/admin/settings).

**Can I see who changed an order?**
Yes. The **Activity** list on the order shows who and when. The [audit log](/admin/audit) has the details.

## Who can do this

| Role | Enter orders | Edit orders | Mark as paid |
|---|---|---|---|
| Admin | Yes | Yes | Yes |
| Support | Yes | No | No |
| Fulfillment | No | Yes, including prices | Yes |
| Finance | No | No | Yes |

For packing, shipping, refunds and everything else about orders, see the [Orders guide](orders.md).
