import { test } from 'node:test';
import assert from 'node:assert/strict';
import { trackOffer, trackOfferTyped } from './track.ts';

test('a typed code is reported to GA4 as offer_applied, source typed', () => {
  const calls: Array<[string, Record<string, unknown>]> = [];
  (globalThis as any).window = { rrTrack: (n: string, p: Record<string, unknown>) => calls.push([n, p]) };
  trackOfferTyped('WELCOME50');
  assert.deepEqual(calls, [['offer_applied', { coupon: 'WELCOME50', source: 'typed' }]]);
});

test('a code tapped in the offer strip at checkout is reported with source banner', () => {
  const calls: Array<[string, Record<string, unknown>]> = [];
  (globalThis as any).window = { rrTrack: (n: string, p: Record<string, unknown>) => calls.push([n, p]) };
  trackOffer('GIFT20', 'banner');
  assert.deepEqual(calls, [['offer_applied', { coupon: 'GIFT20', source: 'banner' }]]);
});

test('no tracker on the page, or a tracker that throws: checkout carries on', () => {
  (globalThis as any).window = {};
  assert.doesNotThrow(() => trackOfferTyped('X'));
  (globalThis as any).window = { rrTrack: () => { throw new Error('blocked'); } };
  assert.doesNotThrow(() => trackOfferTyped('X'));
});
