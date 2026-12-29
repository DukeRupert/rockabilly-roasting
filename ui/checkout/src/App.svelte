<script lang="ts">
  import { tick } from 'svelte';
  import { trackOffer, type OfferSource } from './lib/track';
  import {
    applyCoupon,
    confirmOrder,
    getCart,
    removeCoupon,
    type AddressResponse,
    type AppliedCoupon,
    type CartResponse,
    type CheckoutFulfillmentMethod,
    type LocalFulfillmentMethod,
    type PaymentIntentResponse,
  } from './lib/api';
  import Information from './steps/Information.svelte';
  import Payment from './steps/Payment.svelte';
  import { formatCents } from './lib/format';

  interface Props {
    cartId: string;
    stripeKey: string;
  }

  let { cartId, stripeKey }: Props = $props();

  type Step = 'information' | 'payment';

  let step = $state<Step>('information');
  let cart = $state<CartResponse | null>(null);
  let loading = $state(true);
  let error = $state('');
  // True while we're handling a Stripe redirect-back (Klarna and other async
  // methods). Suppresses the steps UI and shows a finalizing state instead.
  let finalizing = $state(false);

  // Checkout state carried between steps
  let customerId = $state('');
  let addressId = $state('');
  // Checkout's marketing-email box, checked unless the customer unchecks it.
  let marketingOptIn = $state(true);
  let eligibleLocalMethods = $state<LocalFulfillmentMethod[]>([]);
  let localPickupInstructions = $state('');
  let localDeliveryDays = $state('');
  let localDeliveryDate = $state('');
  let localDeliveryCutoff = $state('');
  let preferredLocalFulfillment = $state<CheckoutFulfillmentMethod | ''>('');
  let chosenShippingMethod = $state<CheckoutFulfillmentMethod | ''>('');
  let totals = $state<PaymentIntentResponse | null>(null);

  // Coupon state. pricingVersion bumps whenever the cart's pricing inputs
  // change (coupon applied/removed) so the Payment step knows to recreate
  // the payment intent — same lifecycle as switching shipping method.
  let appliedCoupon = $state<AppliedCoupon | null>(null);
  let couponInput = $state('');
  let couponError = $state('');
  // A members-only code tried by a guest: link to sign in (the cart survives).
  let couponSignInUrl = $state('');
  let couponBusy = $state(false);
  // With no code applied, the code box folds behind "Have a code?" (the
  // ads-launch spec). It opens by itself whenever there is something in it to
  // see: a code being tried (a promo link's, a tapped offer line's) or the
  // reason one didn't work.
  let couponOpen = $state(false);
  const couponBoxOpen = $derived(couponOpen || couponInput !== '' || couponError !== '');
  let pricingVersion = $state(0);

  // Mobile-only: the collapsed order summary above the steps. Collapsed by
  // default so the first form field stays near the top of a phone screen.
  let summaryOpen = $state(false);

  // This app's outermost element, as mounted: the offer-strip tap handler
  // works only while it is still on the page.
  let root = $state<HTMLElement | null>(null);

  const steps: { key: Step; label: string }[] = [
    { key: 'information', label: 'Information' },
    { key: 'payment', label: 'Payment' },
  ];

  let currentStepIndex = $derived(steps.findIndex((s) => s.key === step));

  // Free-shipping nudge. Once totals are priced they are authoritative: the
  // server omits the field for pickup/local delivery (already free), so the
  // nudge disappears. Before that, the cart's figure (after any coupon) stands,
  // except while a coupon change is being re-read: the old figure would be
  // wrong, and announcing it via role=status only to flip it is worse than
  // a moment of silence.
  let cartPricingStale = $state(false);
  let cartRefreshSeq = 0;
  let freeShippingRemaining = $derived(
    totals
      ? totals.free_shipping_remaining
      : cartPricingStale
        ? undefined
        : cart?.free_shipping_remaining,
  );

  $effect(() => {
    handleRedirectBack();
  });

  // handleRedirectBack runs once on mount. If the URL carries Stripe's
  // redirect-back query params (payment_intent + redirect_status) we skip
  // the cart/steps flow entirely and finalize the order against the
  // already-pre-created order row. The server-side handleCheckoutConfirm
  // accepts both `succeeded` and `processing` PI statuses; for `processing`
  // (typical Klarna), the order stays in awaiting+pending and the
  // payment_intent.succeeded webhook will finalize it asynchronously.
  async function handleRedirectBack() {
    const params = new URLSearchParams(window.location.search);
    const paymentIntentId = params.get('payment_intent');
    const redirectStatus = params.get('redirect_status');

    if (!paymentIntentId) {
      // Normal flow — no redirect-back to handle. Load the cart.
      loadCart();
      return;
    }

    if (redirectStatus === 'failed') {
      // Klarna (or another redirect-based method) declined. Drop the query
      // params so a refresh doesn't re-enter this branch, then fall through
      // to the normal cart/steps flow. The server-side webhook will move
      // the linked order to payment_status=failed; the customer can retry.
      window.history.replaceState({}, '', '/checkout');
      error = 'Payment was not completed. You can choose another method below.';
      loadCart();
      return;
    }

    // succeeded or processing — drive the order to confirmation.
    finalizing = true;
    loading = false;
    try {
      const result = await confirmOrder({ payment_intent_id: paymentIntentId });
      window.location.href = result.redirect;
    } catch (e: any) {
      error = e.message || 'Failed to finalize order';
      finalizing = false;
      // Drop the query params so the customer can try again from a clean slate.
      window.history.replaceState({}, '', '/checkout');
      loadCart();
    }
  }

  async function loadCart() {
    try {
      loading = true;
      error = '';
      cart = await getCart();
      appliedCoupon = cart.coupon ?? null;
      if (!cart.items.length) {
        error = 'Your cart is empty.';
      } else if (!appliedCoupon && cart.pending_coupon) {
        // A promo link's code: applied through the code box, so the shopper
        // sees it applied, or sees why not with the code still in the box.
        couponInput = cart.pending_coupon;
        applyCouponInput('link');
      }
    } catch (e: any) {
      error = e.message || 'Failed to load cart';
    } finally {
      loading = false;
    }
  }

  // refreshCart re-reads the cart without the loading state, so pricing-derived
  // fields (free_shipping_remaining) track coupon changes without a flash.
  // Only the latest refresh may land, so two quick coupon changes can't
  // resolve out of order. A failed refresh leaves the nudge hidden rather
  // than showing a figure we know is stale.
  async function refreshCart() {
    const seq = ++cartRefreshSeq;
    cartPricingStale = true;
    try {
      const fresh = await getCart();
      if (seq !== cartRefreshSeq) return;
      cart = fresh;
      cartPricingStale = false;
    } catch {
      // Display-only refresh; keep the cart we have.
    }
  }

  function handleApplyCoupon(e: Event) {
    e.preventDefault();
    applyCouponInput();
  }

  // A tapped offer-strip line whose code checkout takes (data-promo-code, set
  // by the storefront layout) applies here, in place. Following its link
  // would leave checkout for the catalog, which is where shoppers on phones
  // kept landing when they went looking for somewhere to put the code.
  // Capture phase, and stopped there: hx-boost listens on the link itself and
  // would otherwise navigate anyway.
  $effect(() => {
    function onOfferTap(e: MouseEvent) {
      // Nothing unmounts this app when the shopper leaves checkout by a
      // boosted link: htmx swaps #main-content, the offer strip outside it
      // stays, and this listener with it. Once this app's own markup is gone
      // from the page, the strip's links are links again. Its own, not any
      // #checkout-app: Back after a boosted link restores htmx's cached copy
      // of /checkout, a lifeless snapshot with the same ids that this app is
      // not mounted in.
      if (!root?.isConnected) return;
      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      const link = (e.target as Element | null)?.closest?.('a[data-promo-code]');
      if (!link) return;
      const code = (link.getAttribute('data-promo-code') ?? '').trim().toUpperCase();
      // No cart on the page (empty, still loading, finalizing): the link's
      // own promo URL still carries the code to the next checkout.
      if (!code || !cart?.items.length || finalizing) return;
      e.preventDefault();
      e.stopPropagation();
      couponOpen = true;
      revealCouponBox();
      if (appliedCoupon?.code === code) return;
      couponInput = code;
      applyCouponInput('banner');
    }
    document.addEventListener('click', onOfferTap, true);
    return () => document.removeEventListener('click', onOfferTap, true);
  });

  // revealCouponBox scrolls the code box the shopper can see (the phone or
  // the desktop copy) into view, so a banner tap shows its result.
  function revealCouponBox() {
    const box = Array.from(root?.querySelectorAll<HTMLElement>('[data-coupon-box]') ?? []).find(
      (el) => el.offsetParent !== null,
    );
    const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    box?.scrollIntoView({ block: 'center', behavior: reduce ? 'auto' : 'smooth' });
  }

  // applyCouponInput applies whatever is in the code box: typed by the
  // shopper, tapped in the offer strip, or filled in from a promo link (see
  // loadCart). A link's code is not reported as offer_applied here; it was
  // reported when it landed.
  async function applyCouponInput(source: OfferSource | 'link' = 'typed') {
    if (!cart || !couponInput.trim() || couponBusy) return;
    couponBusy = true;
    couponError = '';
    couponSignInUrl = '';
    try {
      const result = await applyCoupon(cart.cart_id, couponInput.trim(), customerId);
      if (!result.valid) {
        couponError = result.error_message || "That code didn't work.";
        couponSignInUrl = result.sign_in_url || '';
        return;
      }
      appliedCoupon = { code: couponInput.trim().toUpperCase(), name: result.discount_name || 'Discount' };
      if (source !== 'link') trackOffer(appliedCoupon.code, source);
      couponInput = '';
      // Invalidate totals so the Payment step re-prices the order.
      totals = null;
      pricingVersion += 1;
      refreshCart();
    } catch (err: any) {
      couponError = err.message || 'Failed to apply code. Please try again.';
    } finally {
      couponBusy = false;
    }
  }

  // openCoupon unfolds the code box from "Have a code?" and puts the cursor
  // in this copy's input (the phone and desktop summaries each have one).
  async function openCoupon(scope: string) {
    couponOpen = true;
    await tick();
    document.getElementById(`${scope}-coupon-code`)?.focus();
  }

  async function handleRemoveCoupon() {
    if (!cart || couponBusy) return;
    couponBusy = true;
    couponError = '';
    try {
      await removeCoupon(cart.cart_id);
      appliedCoupon = null;
      couponOpen = false; // back to the folded link: no code, no box
      totals = null;
      pricingVersion += 1;
      refreshCart();
    } catch (err: any) {
      couponError = err.message || 'Failed to remove code. Please try again.';
    } finally {
      couponBusy = false;
    }
  }

  function handleAddressComplete(e: AddressResponse) {
    customerId = e.customer_id;
    addressId = e.address_id;
    eligibleLocalMethods = e.eligible_local_methods ?? [];
    localPickupInstructions = e.local_pickup_instructions ?? '';
    localDeliveryDays = e.local_delivery_days ?? '';
    localDeliveryDate = e.local_delivery_date ?? '';
    localDeliveryCutoff = e.local_delivery_cutoff ?? '';
    preferredLocalFulfillment = e.preferred_local_fulfillment ?? '';
    // A local-eligible customer always has a real choice: the eligible local
    // method(s) plus "ship it to me". Default to the saved preference when it's
    // one of those options, otherwise the first free local method — never
    // default someone into paid shipping. Non-local addresses (no eligible
    // local methods) get '' and just ship; the UI doesn't ask.
    if (eligibleLocalMethods.length >= 1) {
      const options: CheckoutFulfillmentMethod[] = [...eligibleLocalMethods, 'shipped'];
      chosenShippingMethod =
        preferredLocalFulfillment && options.includes(preferredLocalFulfillment)
          ? preferredLocalFulfillment
          : eligibleLocalMethods[0];
    } else {
      chosenShippingMethod = '';
    }
    totals = null;
    step = 'payment';
  }

  function handleShippingMethodChange(method: CheckoutFulfillmentMethod) {
    chosenShippingMethod = method;
    // Force Payment to recreate the PI with the new method.
    totals = null;
  }

  function handleTotalsLoaded(pi: PaymentIntentResponse) {
    totals = pi;
    // The server dropped the cart's coupon while pricing (and already priced
    // without it), so clear the applied state and say why. No pricingVersion
    // bump: this intent is already the coupon-free one.
    if (pi.coupon_notice) {
      appliedCoupon = null;
      couponError = pi.coupon_notice;
      couponSignInUrl = pi.coupon_sign_in_url || '';
    }
  }
</script>

<!-- Full-bleed paper surface -->
<section bind:this={root} class="-mx-4 sm:-mx-6 lg:-mx-8 relative bg-paper min-h-[calc(100vh-4rem)]">
  <!-- Paper grain overlay -->
  <div
    class="absolute inset-0 opacity-[0.05] pointer-events-none"
    style="background-image: radial-gradient(circle, rgba(14,13,12,0.6) 1px, transparent 1px); background-size: 3px 3px;"
  ></div>
  <div class="relative mx-auto max-w-6xl px-6 sm:px-10 lg:px-14 py-10 sm:py-14">
    <!-- Page heading -->
    <div class="mb-8 sm:mb-10">
      <p
        class="font-oswald text-chrome-deep text-xs font-semibold"
        style="letter-spacing:0.24em; text-transform:uppercase;"
      >
        Checkout
      </p>
      <h1
        class="font-slab text-ink uppercase leading-[0.92] mt-2"
        style="font-size: clamp(2.25rem, 5vw, 3.5rem); letter-spacing:-0.005em;"
      >
        Seal the
        <span
          class="font-script text-rust normal-case inline-block align-baseline"
          style="font-size:1.1em; letter-spacing:0;">deal.</span
        >
      </h1>
    </div>

    <!-- Step indicator -->
    <nav class="mb-10" aria-label="Checkout progress">
      <ol class="flex items-center gap-3 sm:gap-5">
        {#each steps as s, i}
          {#if i > 0}
            <li class="text-chrome-deep" aria-hidden="true">
              <svg
                class="size-4"
                fill="none"
                viewBox="0 0 24 24"
                stroke-width="2.5"
                stroke="currentColor"
              >
                <path stroke-linecap="round" stroke-linejoin="round" d="M8.25 4.5l7.5 7.5-7.5 7.5" />
              </svg>
            </li>
          {/if}
          <li class="flex items-center gap-2">
            {#if i < currentStepIndex}
              <!-- Completed -->
              <span
                class="inline-flex size-6 items-center justify-center border-2 border-ink bg-candle text-ink"
                aria-hidden="true"
              >
                <svg
                  class="size-3.5"
                  fill="none"
                  viewBox="0 0 24 24"
                  stroke-width="3"
                  stroke="currentColor"
                >
                  <path
                    stroke-linecap="round"
                    stroke-linejoin="round"
                    d="m4.5 12.75 6 6 9-13.5"
                  />
                </svg>
              </span>
              <span
                class="font-oswald font-bold text-ink text-[11px]"
                style="letter-spacing:0.2em; text-transform:uppercase;">{s.label}</span
              >
            {:else if i === currentStepIndex}
              <!-- Current -->
              <span
                class="inline-flex size-6 items-center justify-center border-2 border-ink bg-rust text-paper font-special text-xs"
                aria-current="step">{i + 1}</span
              >
              <span
                class="font-oswald font-bold text-rust text-[11px]"
                style="letter-spacing:0.2em; text-transform:uppercase;">{s.label}</span
              >
            {:else}
              <!-- Pending -->
              <span
                class="inline-flex size-6 items-center justify-center border-2 border-chrome-deep/40 bg-cream-hi text-chrome-deep font-special text-xs"
                aria-hidden="true">{i + 1}</span
              >
              <span
                class="font-oswald font-bold text-chrome-deep text-[11px]"
                style="letter-spacing:0.2em; text-transform:uppercase;">{s.label}</span
              >
            {/if}
          </li>
        {/each}
      </ol>
    </nav>

    {#if finalizing}
      <div class="border-2 border-ink bg-cream-hi py-16 px-6 text-center shadow-stamp">
        <p
          class="font-oswald font-bold text-ink text-base"
          style="letter-spacing:0.18em; text-transform:uppercase;"
        >
          Finalizing your order…
        </p>
        <p class="font-oswald text-ink-soft text-sm mt-3" style="letter-spacing:0.04em;">
          Don't close this window.
        </p>
      </div>
    {:else if loading}
      <div class="text-center py-16">
        <p class="font-oswald text-ink-soft text-sm" style="letter-spacing:0.04em;">
          Loading checkout…
        </p>
      </div>
    {:else if error && !cart?.items.length}
      <div class="border-2 border-ink bg-cream-hi py-16 px-6 text-center shadow-stamp">
        <p class="font-oswald text-ink text-base" style="letter-spacing:0.04em;">{error}</p>
        <a
          href="/cart"
          class="btn-stamp inline-flex items-center gap-2 mt-6 bg-rust text-paper border-2 border-ink px-6 py-3 font-oswald font-bold text-sm"
          style="letter-spacing:0.14em; text-transform:uppercase;"
        >
          <svg
            class="size-4"
            fill="none"
            viewBox="0 0 24 24"
            stroke-width="2.5"
            stroke="currentColor"
            aria-hidden="true"
          >
            <path stroke-linecap="round" stroke-linejoin="round" d="M10.5 19.5 3 12m0 0 7.5-7.5M3 12h18" />
          </svg>
          Return to cart
        </a>
      </div>
    {:else if cart}
        <!-- The code box. data-coupon-box: a tapped offer banner scrolls the
             visible copy into view (see the banner handler above). -->
        {#snippet couponBox(scope: string)}
          <div data-coupon-box>
            {#if appliedCoupon}
              <div class="flex items-center justify-between gap-3" role="status">
                <p class="font-oswald text-ink text-sm min-w-0" style="letter-spacing:0.04em;">
                  <span class="font-special text-rust">{appliedCoupon.code}</span>
                  <span class="text-ink-soft"> · {appliedCoupon.name}</span>
                </p>
                <button
                  type="button"
                  onclick={handleRemoveCoupon}
                  disabled={couponBusy}
                  class="font-oswald font-bold text-[10px] text-chrome-deep hover:text-rust transition-colors disabled:opacity-50"
                  style="letter-spacing:0.18em; text-transform:uppercase;"
                >
                  Remove
                </button>
              </div>
            {:else if !couponBoxOpen}
              <button
                type="button"
                onclick={() => openCoupon(scope)}
                class="font-oswald font-bold text-rust text-xs underline underline-offset-4 hover:text-ink transition-colors"
                style="letter-spacing:0.06em;"
              >Have a code?</button>
            {:else}
              <form onsubmit={handleApplyCoupon} class="flex gap-2">
                <label for={`${scope}-coupon-code`} class="sr-only">Coupon code</label>
                <input
                  id={`${scope}-coupon-code`}
                  type="text"
                  bind:value={couponInput}
                  placeholder="Coupon code"
                  autocomplete="off"
                  autocapitalize="characters"
                  spellcheck="false"
                  class="paper-input min-w-0 flex-1 border-2 border-ink bg-paper px-3 py-2 font-special text-sm text-ink uppercase placeholder:normal-case placeholder:font-oswald placeholder:text-chrome-deep focus:outline-none"
                  style="letter-spacing:0.08em;"
                />
                <button
                  type="submit"
                  disabled={couponBusy || !couponInput.trim()}
                  class="font-oswald font-bold text-[11px] text-ink border-2 border-ink bg-paper-warm px-4 py-2 hover:bg-ink hover:text-paper transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
                  style="letter-spacing:0.16em; text-transform:uppercase;"
                >
                  {couponBusy ? 'Checking…' : 'Apply'}
                </button>
              </form>
            {/if}
            {#if couponError}
              <p class="mt-2 font-oswald font-bold text-rust text-xs" role="alert">
                {couponError}
                {#if couponSignInUrl}
                  <a href={couponSignInUrl} class="underline text-ink hover:text-rust">Go to sign in</a>
                {/if}
              </p>
            {/if}
          </div>
        {/snippet}
        {#snippet orderSummary(scope: string)}
          <!-- Only rendered inside the `cart` branch below; the guard is for the
               type checker, which does not carry that narrowing into a snippet. -->
          {#if cart}
            <ul class="divide-y-2 divide-ink/30">
              {#each cart.items as item}
                <li class="py-3 flex items-start gap-3">
                  <span
                    class="flex-shrink-0 w-12 h-12 bg-paper-warm border-2 border-ink overflow-hidden"
                    aria-hidden="true"
                  >
                    {#if item.thumbnail_url}
                      <img
                        src={item.thumbnail_url}
                        alt=""
                        width="96"
                        height="96"
                        class="h-full w-full object-cover object-center"
                        loading="lazy"
                      />
                    {:else}
                      <span
                        class="flex h-full w-full items-center justify-center font-slab text-ink text-base leading-none uppercase"
                      >
                        {item.product_title.slice(0, 1)}
                      </span>
                    {/if}
                  </span>
                  <div class="min-w-0 flex-1">
                    <p
                      class="font-slab text-ink uppercase leading-[1.0] text-sm"
                      style="letter-spacing:-0.005em;"
                    >
                      {item.product_title}
                    </p>
                    {#if item.tags?.length}
                      <p class="font-oswald font-bold text-ink text-xs mt-1" style="letter-spacing:0.1em; text-transform:uppercase;">{item.tags.join(' · ')}</p>
                    {/if}
                    <p class="font-special text-chrome-deep text-xs mt-1">
                      {#if item.variant_label}{item.variant_label} · {/if}qty {item.quantity}
                    </p>
                  </div>
                  <p class="font-special text-ink text-sm shrink-0">
                    {formatCents(item.line_total)}
                  </p>
                </li>
              {/each}
            </ul>
            <!-- On phones the code box sits outside this collapsed panel; see
                 the mobile summary below. -->
            {#if scope === 'desktop'}
              <div class="mt-4 pt-4 border-t-2 border-ink">
                {@render couponBox(scope)}
              </div>
            {/if}
            <dl class="mt-4 pt-4 border-t-2 border-ink space-y-2">
              <div class="flex items-baseline justify-between">
                <dt class="font-oswald text-ink-soft text-sm" style="letter-spacing:0.04em;">
                  Subtotal
                </dt>
                <dd class="font-special text-ink text-base">{formatCents(cart.subtotal)}</dd>
              </div>
              {#if totals && totals.discount_total > 0}
                <div class="flex items-baseline justify-between">
                  <dt class="font-oswald text-rust text-sm" style="letter-spacing:0.04em;">
                    {totals.discount_name || 'Discount'}
                  </dt>
                  <dd class="font-special text-rust text-sm">
                    −{formatCents(totals.discount_total)}
                  </dd>
                </div>
              {/if}
              <div class="flex items-baseline justify-between">
                <dt class="font-oswald text-chrome-deep text-sm" style="letter-spacing:0.04em;">
                  Shipping
                </dt>
                <dd class="font-special text-chrome-deep text-sm">
                  {#if !totals}
                    Calculated next step
                  {:else if totals.shipping_total === 0}
                    {totals.shipping_label || 'Free'}
                  {:else}
                    {formatCents(totals.shipping_total)}
                  {/if}
                </dd>
              </div>
              {#if totals && totals.tax_total > 0}
                <div class="flex items-baseline justify-between">
                  <dt class="font-oswald text-chrome-deep text-sm" style="letter-spacing:0.04em;">
                    {totals.tax_label || 'Tax'}
                  </dt>
                  <dd class="font-special text-chrome-deep text-sm">
                    {formatCents(totals.tax_total)}
                  </dd>
                </div>
              {/if}
            </dl>
            <div role="status" class="mt-2">
              {#if freeShippingRemaining !== undefined && freeShippingRemaining > 0}
                <p class="font-oswald text-rust text-xs" style="letter-spacing:0.06em;">
                  You're {formatCents(freeShippingRemaining)} away from free shipping.
                  <a href="/catalog" class="font-bold underline underline-offset-2 hover:text-ink">Keep shopping</a>
                </p>
              {:else if freeShippingRemaining === 0 && !totals}
                <p class="font-oswald text-rust text-xs" style="letter-spacing:0.06em;">
                  Order up! Shipping's on the house.
                </p>
              {/if}
            </div>
            <div
              class="mt-4 pt-3 border-t-2 border-ink flex items-baseline justify-between"
            >
              <span
                class="font-slab text-ink text-lg uppercase"
                style="letter-spacing:0.02em;">Total</span
              >
              <span class="font-special text-ink text-xl">
                {formatCents(totals ? totals.amount : cart.subtotal)}
              </span>
            </div>
          {/if}
        {/snippet}

        <!-- Mobile order summary. The sidebar only sticks at lg; on a phone it
             sits below the form, so the total the customer is about to pay is
             two screens away from the pay button. Collapsed by default so it
             doesn't push the first field down. -->
        <div class="lg:hidden mb-6 border-2 border-ink bg-cream-hi shadow-stamp">
          <button
            type="button"
            onclick={() => (summaryOpen = !summaryOpen)}
            aria-expanded={summaryOpen}
            aria-controls="mobile-order-summary"
            class="flex w-full items-center justify-between gap-3 px-5 py-4 min-h-12 text-left"
          >
            <span
              class="font-oswald font-bold text-candle text-[11px]"
              style="letter-spacing:0.24em; text-transform:uppercase;"
            >
              Order summary
            </span>
            <span class="flex items-center gap-2">
              <span class="font-special text-ink text-base"
                >{formatCents(totals ? totals.amount : cart.subtotal)}</span
              >
              <svg
                class="size-4 text-ink motion-safe:transition-transform"
                class:rotate-180={summaryOpen}
                fill="none"
                viewBox="0 0 24 24"
                stroke-width="2.5"
                stroke="currentColor"
                aria-hidden="true"
              >
                <path stroke-linecap="round" stroke-linejoin="round" d="m19.5 8.25-7.5 7.5-7.5-7.5" />
              </svg>
            </span>
          </button>
          <!-- The code box stays out of the collapsed panel: shoppers with a
               code from the offer strip couldn't find it behind the toggle. -->
          <div class="px-5 pb-4 pt-4 border-t-2 border-ink">
            {@render couponBox('mobile')}
          </div>
          <!-- Rendered whether or not it is open, so the button's aria-controls
               reference resolves; hidden collapses it and takes its contents out
               of the tab order. The mobile and desktop copies scope their input
               ids so the two summaries never collide. -->
          <div
            id="mobile-order-summary"
            hidden={!summaryOpen}
            class="px-5 pb-5 pt-4 border-t-2 border-ink"
          >
            {@render orderSummary('mobile')}
          </div>
        </div>

      <div class="lg:grid lg:grid-cols-5 lg:gap-x-10">
        <!-- Main content -->
        <div class="lg:col-span-3">
          {#if step === 'information'}
            <Information {cart} bind:marketingOptIn onComplete={handleAddressComplete} />
          {:else if step === 'payment'}
            <Payment
              {cart}
              {stripeKey}
              {customerId}
              {addressId}
              {marketingOptIn}
              {eligibleLocalMethods}
              {localPickupInstructions}
              {localDeliveryDays}
              {localDeliveryDate}
              {localDeliveryCutoff}
              shippingMethod={chosenShippingMethod}
              {pricingVersion}
              onShippingMethodChange={handleShippingMethodChange}
              totalsLoaded={handleTotalsLoaded}
              onBack={() => (step = 'information')}
            />
          {/if}
        </div>

        <!-- Order summary sidebar (desktop) -->
        <aside class="hidden lg:block lg:mt-0 lg:col-span-2">
          <div class="border-2 border-ink bg-cream-hi shadow-stamp p-6 sm:p-7 lg:sticky lg:top-24">
            <p
              class="font-oswald font-bold text-candle text-[11px] mb-4 pb-2 border-b-2 border-ink"
              style="letter-spacing:0.24em; text-transform:uppercase;"
            >
              Order summary
            </p>
            {@render orderSummary('desktop')}
          </div>
        </aside>
      </div>
    {/if}
  </div>
</section>
