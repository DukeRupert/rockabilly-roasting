import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFailure, PAYMENT_NEEDS_ATTENTION } from './failure.ts';

test('a JSON error keeps its message, code and field errors', () => {
  const f = readFailure(
    409,
    JSON.stringify({ error: 'We received your payment', code: PAYMENT_NEEDS_ATTENTION }),
  );
  assert.equal(f.message, 'We received your payment');
  assert.equal(f.code, PAYMENT_NEEDS_ATTENTION);

  const g = readFailure(422, JSON.stringify({ error: 'bad', errors: { zip: 'required' } }));
  assert.deepEqual(g.errors, { zip: 'required' });
});

test('the rate limiter plain-text 429 is shown as written, not as a parse error', () => {
  const f = readFailure(429, 'Too many attempts. Please wait about 8 minutes and try again.\n');
  assert.equal(f.message, 'Too many attempts. Please wait about 8 minutes and try again.');
  assert.equal(f.code, 'rate_limited');
});

test('a 429 with an HTML or empty body gets the generic sentence', () => {
  assert.match(readFailure(429, '<html>slow down</html>').message, /Too many attempts/);
  assert.match(readFailure(429, '').message, /Too many attempts/);
  assert.equal(readFailure(429, '').code, 'rate_limited');
});

test('other non-JSON failures name the status', () => {
  assert.equal(
    readFailure(502, '<html>bad gateway</html>').message,
    'Something went wrong (error 502). Please try again.',
  );
});
