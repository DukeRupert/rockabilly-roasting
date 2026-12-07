export interface CartItem {
  variant_id: string;
  product_title: string;
  // Human-readable option summary ("Whole Bean · 12oz"); absent for
  // single-variant products. Preferred over the SKU for display.
  variant_label?: string;
  thumbnail_url?: string;
  sku: string;
  quantity: number;
  unit_price: number;
  line_total: number;
}

// CheckoutPrefill mirrors the server's prefill payload: contact info and
// default address for a signed-in customer. All fields may be empty strings.
export interface CheckoutPrefill {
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

// AppliedCoupon describes a coupon already attached to the cart and still
// valid — used to restore the applied state after a reload.
export interface AppliedCoupon {
  code: string;
  name: string;
}

export interface CartResponse {
  cart_id: string;
  items: CartItem[];
  subtotal: number;
  currency: string;
  // Present only when the visitor has a customer session.
  prefill?: CheckoutPrefill;
  coupon?: AppliedCoupon;
  // A code a promo link left, offered only while the cart has no coupon.
  pending_coupon?: string;
  // Cents still needed (after coupon) for free shipping; 0 once met. Absent
  // when the shop has no free-shipping threshold.
  free_shipping_remaining?: number;
}

export interface AddressRequest {
  email: string;
  phone?: string;
  first_name: string;
  last_name: string;
  line1: string;
  line2?: string;
  city: string;
  state: string;
  postal_code: string;
  country: string;
}

export type LocalFulfillmentMethod = 'local_delivery' | 'pickup';

// The fulfillment options a customer can choose at checkout: the eligible local
// method(s) plus 'shipped' — opting out of free local fulfillment to have the
// order mailed (charged at the standard rate). The server only ever reports
// local methods in eligible_local_methods; 'shipped' is always offered on top.
export type CheckoutFulfillmentMethod = LocalFulfillmentMethod | 'shipped';

export interface AddressResponse {
  address_id: string;
  customer_id: string;
  eligible_local_methods: LocalFulfillmentMethod[];
  local_pickup_instructions?: string;
  local_delivery_days?: string;
  // The specific run an order placed now would ride ("Thursday, August 13"),
  // and the order-by cutoff that decided it ("9am"). Absent when the merchant
  // has no delivery schedule configured, in which case the UI falls back to the
  // vaguer local_delivery_days phrasing.
  local_delivery_date?: string;
  local_delivery_cutoff?: string;
  preferred_local_fulfillment?: CheckoutFulfillmentMethod;
}

export interface PaymentIntentRequest {
  cart_id: string;
  address_id: string;
  customer_id: string;
  shipping_method?: CheckoutFulfillmentMethod | '';
  // Checkout's marketing-email box; the server subscribes on confirmation.
  marketing_opt_in?: boolean;
}

export interface PaymentIntentResponse {
  client_secret: string;
  amount: number;
  currency: string;
  subtotal: number;
  discount_total: number;
  discount_name?: string;
  coupon_code?: string;
  tax_total: number;
  tax_label?: string;
  shipping_total: number;
  shipping_label?: string;
  // Set when a coupon on the cart was refused while pricing this intent (for
  // example a one-per-customer code this shopper has already used). The
  // server has already taken it off the cart and priced without it.
  coupon_notice?: string;
  // Set with coupon_notice when the dropped code is for members.
  coupon_sign_in_url?: string;
  // Present only for carrier-shipped orders when a threshold is configured.
  free_shipping_remaining?: number;
}

export interface ConfirmRequest {
  payment_intent_id: string;
  // The server ignores these now (the order is keyed by payment_intent_id and
  // was created at PI-creation time) but legacy clients may still send them.
  cart_id?: string;
  customer_id?: string;
  address_id?: string;
}

export interface ConfirmResponse {
  order_id: string;
  order_number: string;
  redirect: string;
}

// ApiError carries the full shape of a failed checkout API response so callers
// can react beyond the message string: `errors` is the per-field validation map
// the address endpoint returns on 422, and `code` is a stable machine tag (e.g.
// "address_incomplete") the payment step uses to route the buyer back to the
// step that can fix the problem.
export class ApiError extends Error {
  status: number;
  code?: string;
  errors?: Record<string, string>;

  constructor(
    message: string,
    status: number,
    code?: string,
    errors?: Record<string, string>,
  ) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.errors = errors;
  }
}

async function request<T>(url: string, options?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    headers: { 'Content-Type': 'application/json' },
    ...options,
  });

  let data: any = null;
  try {
    data = await res.json();
  } catch {
    // Non-JSON body (e.g. a proxy/gateway error page). Fall through to a
    // generic message keyed off the status code below.
  }

  if (!res.ok) {
    const message =
      (data && data.error) ||
      `Something went wrong (error ${res.status}). Please try again.`;
    throw new ApiError(message, res.status, data?.code, data?.errors);
  }
  return data as T;
}

export function getCart(): Promise<CartResponse> {
  return request<CartResponse>('/api/checkout/cart');
}

export function submitAddress(addr: AddressRequest): Promise<AddressResponse> {
  return request<AddressResponse>('/api/checkout/address', {
    method: 'POST',
    body: JSON.stringify(addr),
  });
}

export interface ApplyCouponResponse {
  valid: boolean;
  discount_name?: string;
  discount_type?: string;
  discount_value?: number;
  error_message?: string;
  // Set when the code is for members and the shopper isn't signed in.
  sign_in_url?: string;
}

// customerId is sent once the information step has identified the shopper,
// so a code they have already used is refused here rather than at payment.
export function applyCoupon(cartId: string, code: string, customerId?: string): Promise<ApplyCouponResponse> {
  return request<ApplyCouponResponse>('/api/checkout/coupon', {
    method: 'POST',
    body: JSON.stringify({ cart_id: cartId, code, customer_id: customerId || undefined }),
  });
}

export function removeCoupon(cartId: string): Promise<void> {
  return request<void>('/api/checkout/coupon', {
    method: 'DELETE',
    body: JSON.stringify({ cart_id: cartId }),
  });
}

export function createPaymentIntent(req: PaymentIntentRequest): Promise<PaymentIntentResponse> {
  return request<PaymentIntentResponse>('/api/checkout/payment-intent', {
    method: 'POST',
    body: JSON.stringify(req),
  });
}

export function confirmOrder(req: ConfirmRequest): Promise<ConfirmResponse> {
  return request<ConfirmResponse>('/api/checkout/confirm', {
    method: 'POST',
    body: JSON.stringify(req),
  });
}
