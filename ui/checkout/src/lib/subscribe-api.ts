import { readFailure } from './failure';

// One line of the box being signed up for. Mirrors internal/web/subscribe.go's
// subscribeLineRequest — a variant, the plan it renews on, and how many.
export interface SubscribeLineRequest {
  plan_id: string;
  variant_id: string;
  quantity: number;
}

export interface SubscribePaymentIntentRequest {
  lines: SubscribeLineRequest[];
  email: string;
  first_name: string;
  last_name: string;
  line1: string;
  line2?: string;
  city: string;
  state: string;
  postal_code: string;
  country: string;
  /**
   * The PI the client is abandoning (address edited after the payment
   * element mounted, or a line added/removed). The server cancels it so its
   * pre-created order is cleaned up via the payment_intent.canceled webhook.
   */
  previous_payment_intent_id?: string;
  /** A coupon code the shopper entered, sent with every create. */
  coupon_code?: string;
}

// SubscribeLinePriced is what one line of the box actually costs, read back
// from the server rather than computed here: nothing is priced in the
// browser. Matched to a box line by plan_id and variant_id together: one
// variant on two plans is two lines at two prices, and a match on the variant
// alone puts both prices on one of them.
export interface SubscribeLinePriced {
  plan_id: string;
  variant_id: string;
  unit_price: number;
  quantity: number;
  subtotal: number;
}

export interface SubscribePaymentIntentResponse {
  client_secret: string;
  /** Total being charged: item subtotal + shipping + tax. */
  amount: number;
  currency: string;
  subtotal: number;
  shipping_total: number;
  shipping_label?: string;
  tax_total: number;
  tax_label?: string;
  /** What the coupon took off this first order; 0 without one. */
  discount_total: number;
  discount_name?: string;
  /** The code that was applied, when one was. */
  coupon_code?: string;
  /** Why the code sent was not applied; the total is priced without it. */
  coupon_notice?: string;
  /** Set with coupon_notice when the code is for signed-in members. */
  coupon_sign_in_url?: string;
  lines: SubscribeLinePriced[];
  /** After today: one entry per plan in the box, without today's code. */
  renewals?: SubscribeRenewal[];
}

export interface SubscribeRenewal {
  plan_id: string;
  /** "every 2 weeks" */
  every: string;
  /** "Jan 8, 2027", in the shop's time zone. */
  starts: string;
  amount: number;
}

export interface SubscribeConfirmRequest {
  payment_intent_id: string;
}

export interface SubscribePurchaseItem {
  item_id: string;
  item_name: string;
  item_variant?: string;
  item_category?: string;
  price_cents: number;
  quantity: number;
}

export interface SubscribePurchase {
  transaction_id: string;
  currency: string;
  value_cents: number;
  tax_cents: number;
  shipping_cents: number;
  items: SubscribePurchaseItem[];
}

export interface SubscribeConfirmResponse {
  /** Every subscription the signup started. */
  subscription_ids?: string[];
  /** Set only when there is exactly one. */
  subscription_id?: string;
  order_id: string;
  /** The order confirmation page to go to, when the order is known. */
  redirect?: string;
  /**
   * The signup order's analytics payload (amounts in cents), handed to the
   * layout's rrPurchase helper for GA4 and Google Ads.
   */
  purchase?: SubscribePurchase;
  /**
   * "active" when the subscription exists; "processing" when payment is
   * settling asynchronously and the webhook will activate it server-side.
   */
  status: 'active' | 'processing';
}

// SubscribeError carries the server's machine tag with its message, so the
// page can tell "your payment arrived but the order needs us" from a failure.
export class SubscribeError extends Error {
  status: number;
  code?: string;

  constructor(message: string, status: number, code?: string) {
    super(message);
    this.name = 'SubscribeError';
    this.status = status;
    this.code = code;
  }
}

async function request<T>(url: string, options?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    headers: { 'Content-Type': 'application/json' },
    ...options,
  });
  const text = await res.text();
  if (!res.ok) {
    const failure = readFailure(res.status, text);
    throw new SubscribeError(failure.message, res.status, failure.code);
  }
  return JSON.parse(text) as T;
}

export interface SubscribePrefill {
  email: string;
  phone?: string;
  first_name?: string;
  last_name?: string;
  line1?: string;
  line2?: string;
  city?: string;
  state?: string;
  postal_code?: string;
  country?: string;
}

export interface SubscribeContextResponse {
  prefill: SubscribePrefill | null;
}

// getSubscribeContext returns the signed-in customer's contact + default
// address to prefill the form. Resolves to null prefill for guests; callers
// treat any failure as "no prefill" and never block the form on it.
export function getSubscribeContext(): Promise<SubscribeContextResponse> {
  return request<SubscribeContextResponse>('/api/subscribe/context');
}

export function createSubscribePaymentIntent(
  req: SubscribePaymentIntentRequest,
): Promise<SubscribePaymentIntentResponse> {
  return request<SubscribePaymentIntentResponse>('/api/subscribe/payment-intent', {
    method: 'POST',
    body: JSON.stringify(req),
  });
}

export function confirmSubscription(
  req: SubscribeConfirmRequest,
): Promise<SubscribeConfirmResponse> {
  return request<SubscribeConfirmResponse>('/api/subscribe/confirm', {
    method: 'POST',
    body: JSON.stringify(req),
  });
}

// One item the "Add another item" picker can offer, and the plans it can put
// that item on. Fed by GET /api/subscribe/catalog: the retail catalog's
// subscribable, priced variants.
export interface SubscribeCatalogVariant {
  variant_id: string;
  product_title: string;
  variant_label: string;
  base_price: number;
  // A limited-run coffee, sold while supplies last.
  seasonal: boolean;
  tags?: string[];
}

export interface SubscribeCatalogPlan {
  plan_id: string;
  name: string;
  discount_pct: number;
}

export interface SubscribeCatalogResponse {
  variants: SubscribeCatalogVariant[];
  plans: SubscribeCatalogPlan[];
}

export function getSubscribeCatalog(): Promise<SubscribeCatalogResponse> {
  return request<SubscribeCatalogResponse>('/api/subscribe/catalog');
}
