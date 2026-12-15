// offer_applied for GA4 (ads-launch spec, tracking step 35): a code the
// shopper typed and the server accepted. Codes from a promo link are reported
// by the page itself (the layout reads rr_offer_link), so these apps report
// typed codes only. A no-op where the storefront's tracker isn't loaded.
declare global {
  interface Window {
    rrTrack?: (name: string, params: Record<string, unknown>) => void;
  }
}

// How a code reached the box, when the app is the one to report it: typed,
// or tapped in the offer strip at checkout (which applies it in place).
export type OfferSource = 'typed' | 'banner';

export function trackOfferTyped(code: string): void {
  trackOffer(code, 'typed');
}

export function trackOffer(code: string, source: OfferSource): void {
  try {
    window.rrTrack?.('offer_applied', { coupon: code, source });
  } catch {
    // Analytics never breaks checkout.
  }
}
