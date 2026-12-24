// What a failed checkout API call tells the shopper.
//
// The JSON endpoints answer errors as {"error": "...", "code": "..."}, but the
// rate limiter answers 429 in plain text, and a proxy in front can answer
// anything. Reading that body as JSON throws a SyntaxError whose message
// ("Unexpected token T in JSON...") used to be what the shopper saw.

export interface Failure {
  message: string;
  code?: string;
  errors?: Record<string, string>;
}

// Sent with a 409 when a payment was taken for an order that had already been
// cancelled. The shopper must not be invited to pay again.
export const PAYMENT_NEEDS_ATTENTION = 'payment_needs_attention';

const RATE_LIMITED_FALLBACK =
  'Too many attempts. Please wait a few minutes and try again.';

// readFailure turns a non-OK response body into what to show. text is the raw
// body; it may be JSON, plain text or empty.
export function readFailure(status: number, text: string): Failure {
  let data: any = null;
  try {
    data = JSON.parse(text);
  } catch {
    // Not JSON. Fall through to the status.
  }
  if (data && typeof data.error === 'string' && data.error) {
    return { message: data.error, code: data.code, errors: data.errors };
  }
  if (status === 429) {
    // The limiter's plain-text body says how long to wait. Anything else that
    // arrives as 429 gets the generic sentence rather than a stack of HTML.
    const plain = text.trim();
    const looksPlain = plain !== '' && plain.length < 200 && !plain.startsWith('<');
    return { message: looksPlain ? plain : RATE_LIMITED_FALLBACK, code: 'rate_limited' };
  }
  return { message: `Something went wrong (error ${status}). Please try again.` };
}
