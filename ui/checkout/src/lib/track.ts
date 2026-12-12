// offer_applied for GA4 (ads-launch spec, tracking step 35): a code the
// shopper typed and the server accepted. Codes from a promo link are reported
// by the page itself (the layout reads rr_offer_link), so these apps report
// typed codes only. A no-op where the storefront's tracker isn't loaded.
declare global {
  interface Window {
    rrTrack?: (name: string, params: Record<string, unknown>) => void;
  }
}

export function trackOfferTyped(code: string): void {
  try {
    window.rrTrack?.('offer_applied', { coupon: code, source: 'typed' });
  } catch {
    // Analytics never breaks checkout.
  }
}
