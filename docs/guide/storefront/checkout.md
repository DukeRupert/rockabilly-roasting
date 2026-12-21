# Checkout Guide

This guide covers everything from starting checkout to receiving your order confirmation at Rockabilly Roasting Co.

---

## Starting Checkout

From your cart page, click the red "Checkout" button. This takes you to `/checkout`, where a dedicated checkout application loads in your browser.

You do not need an account to check out. The system creates a guest customer record using the email address you provide during checkout.

## The Checkout Flow

Checkout is handled by a step-by-step interface. Here is what to expect:

### Step 1: Review Your Cart

The checkout page loads your current cart and displays each item with its name, SKU, quantity, unit price, and line total, along with your cart subtotal. This is your last chance to confirm what you are ordering before entering your details.

On a wide screen the order summary sits beside the form throughout. On a phone it
is a collapsed "Order summary" bar above the form showing the running total, with
a **Have a code?** link just below it, always in view; tap the bar to expand the full
item list and totals.

If the offer strip at the top of the page names a code that works on this order,
tapping that line at checkout applies the code in place, without leaving the page.

### Step 2: Shipping Address

You will be asked to fill in:

| Field | Required |
|-------|----------|
| Email address | Yes |
| First name | Yes |
| Last name | Yes |
| Street address (Line 1) | Yes |
| Apartment, suite, etc. (Line 2) | No |
| City | Yes |
| State | Yes |
| Postal code | Yes |
| Country | Defaults to US |

Under the email address is a box: "Email me about new roasts, restocks and shop news." It starts checked. Leave it checked and, once your order goes through, we email you a link to confirm you want our emails; you're on the list once you click it. Uncheck it and you aren't. An abandoned checkout never signs you up, and every email from the list has an unsubscribe link.

All required fields must be filled in before you can continue. If anything is missing, you will see a specific message next to the field that needs attention.

After you submit your address, the system saves it and either finds your existing customer account by email or creates a new guest account.

### Step 3: Apply a Coupon Code (Optional)

Most of our offers apply on their own when you follow the link. You'll see the discount as its own line before you pay. If you have a code to type in, tap **Have a code?** in the order summary, type it and press **Apply**. The system validates the code and shows you the discount details if it is accepted.

**What can go wrong with coupon codes:**

- "That code doesn't look right." -- The code was not recognized. Double-check for typos.
- "That code has already been used." -- Single-use codes can only be redeemed once.
- "You've already used that code. It's good for one order per customer." -- Some codes can be used by everyone, but only once each. Once you've entered your email, checkout can tell you've used it before.
- "That code is for Daily Grind members. Sign in to use it." -- Members-only codes need you to be signed in. Use the **Go to sign in** link; your cart will still be here when you come back.
- "That code is for Daily Grind members, on orders placed from their own account." -- You're signed in, but either your subscription isn't active, or the order is going under a different email address than your account's.
- "That code is for new Daily Grind subscriptions. Use it when you sign up." -- Welcome codes work on the subscribe page, not at regular checkout.
- "That's your own referral code. Share it with a friend: it's for their first order." -- Referral codes are for friends you share them with.
- "That code isn't active yet." -- The promotion hasn't started.
- "That code is no longer active." -- The promotion has been turned off.
- "That code has expired." -- The promotion's end date has passed.
- "Your order doesn't meet the minimum for that code." -- Add more to your cart to reach the code's minimum order.

A code is checked again when the payment form loads. If it no longer applies (for example, it's a one-per-customer code and the email you entered has used it before), it's removed, your total is updated, and the message explains why before you pay.

If a code is accepted, you will see the discount name and how much you are saving. You can remove an applied coupon if you change your mind.

**Discount types:**

- **Percentage discount** -- Takes a percentage off your subtotal (e.g., 15% off)
- **Fixed amount discount** -- Takes a flat dollar amount off your subtotal (e.g., $5 off). If the discount exceeds your subtotal, it reduces your total to zero (before tax).

Some discounts have a minimum order amount. If your cart does not meet the minimum, the coupon will not apply.

### Step 4: Payment

#### How you'll get it

If your ZIP is inside the local delivery zone, you choose how the order reaches you before paying:

- **Free local delivery** -- shows the actual day it goes out ("Out for delivery Thursday, August 13"), not just the general schedule, along with the order-by cutoff that decided it. Orders placed before the cutoff on a delivery day ride that day's run; after it, they wait for the next one.
- **Free pickup at the shop** -- shown when the shop has pickup switched on, with the address and hours.
- **Ship it to me** -- always offered. Opting out of free local fulfillment means paying the standard shipping rate.

Outside the local zone, there's no choice to make and the order simply ships.

The date shown is worked out when you save your address. If you leave checkout open past the cutoff, the order is placed against a freshly calculated date and your confirmation email carries the real one.

#### Totals

After your address is saved, the system calculates your final total:

- **Subtotal** -- The total price of all items in your cart
- **Discount** -- Subtracted from the subtotal if a coupon is applied (tax is calculated on the discounted amount)
- **Tax** -- Calculated based on your shipping address and the store's tax configuration
- **Total** -- What you will be charged

Payment is processed securely through Stripe. You will see a credit card form where you enter your card number, expiration date, and security code (CVC). Your card details go directly to Stripe and are never stored on the Rockabilly Roasting website.

Click the payment button to submit your order.

### What Happens During Payment

When you click pay:

1. A Stripe PaymentIntent is created for your exact order total
2. Stripe processes your card
3. If the payment succeeds, the system verifies the charged amount matches your order total
4. Your order is created with all line items, shipping address, and any applied discount
5. Your cart is cleared
6. A confirmation email is queued for delivery
   - If you left the email box checked, a separate email asks you to confirm you want our emails
7. You are redirected to the confirmation page

## Order Confirmation

After a successful payment, you land on the order confirmation page. You will see:

- "You're in." and your order number
- The email address your confirmation went to
- What happens next: we roast your coffee, it ships within 1 to 3 business days (or, for local delivery, the day it rides the van), and you get an email when it leaves
- "Where did you hear about us?" with a row of answers. Tap one, or skip it. There's no button to press
- A "Keep shopping" link back to the catalog

New Daily Grind members also see their referral link, with a **Copy my link** button. See [Share the Daily Grind](subscriptions.md#share-the-daily-grind).

**Save your order number.** You will need it if you contact customer support about your order.

The page stays available if you refresh your browser. Your email address, the question and the referral link show only in the browser you paid in, for one day. Anyone else who opens the page sees just the order number and what happens next.

## What Happens After You Order

Once your order is confirmed:

1. **Confirmation email** -- You will receive an email at the address you provided during checkout with your order details.
2. **Order processing** -- The Rockabilly Roasting team reviews and prepares your order. Your coffee is roasted fresh.
3. **Fulfillment** -- Your order is packed and shipped. You will be notified when it is on its way.

### If you chose local delivery

Your confirmation email names the delivery run your order is booked on, and the order-by cutoff that decided it.

If that's longer than you want to wait, the email includes a **Switch to pickup** link. It opens a page showing your current delivery date and the shop's address and hours; nothing changes until you press the button. Once you confirm, your order is packed and held at the shop, and you get an email when it's ready to collect.

A few things worth knowing:

- The link expires after 14 days, and stops working once your order has been packed or sent out. Either way, email info@rockabillyroasting.com and the shop can sort it by hand.
- Local delivery and pickup are both free, so switching never changes what you paid.
- Changed your mind after switching? Get in touch and the shop will put it back on the van.

If the shop isn't offering pickup at the moment, the email asks you to email info@rockabillyroasting.com instead.

## Common Issues

### Payment Declined

If your card is declined, Stripe will show an error message in the payment form. Common reasons include:

- Incorrect card number, expiration date, or CVC
- Insufficient funds
- Card issuer declined the transaction (contact your bank)
- Card expired

You can correct the information and try again without losing your cart or address details.

### "Cart is empty"

If you see this error at checkout, your cart may have expired (carts last 30 days) or been cleared. Go back to the catalog, add your items again, and return to checkout.

### "Payment amount does not match order total"

This rare error means the amount Stripe charged does not match what the server calculated. Your payment may need to be reviewed. Contact Rockabilly Roasting at 509-492-0668 or info@rockabillyroasting.com for help.

### Page Loads But Nothing Appears

The checkout uses a JavaScript application that loads separately from the rest of the site. If it does not appear:

- Make sure JavaScript is enabled in your browser
- Try refreshing the page
- Clear your browser cache and try again
- Try a different browser

### Coupon Code Not Working

See the coupon error messages in Step 3 above. If you believe a code should be valid, contact customer support with the code and your order details.

## Tips

- **Your cart persists for 30 days** -- You can leave and come back without losing your items.
- **You do not need an account** -- Guest checkout is fully supported. An account is created automatically using your email address.
- **Secure payment** -- All payment processing happens through Stripe. Your card information is never stored on the Rockabilly Roasting servers.
- **Confirmation email** -- Check your spam folder if you do not see it within a few minutes.
