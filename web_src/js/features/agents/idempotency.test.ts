import {newIdempotencyKey} from './idempotency.ts';

test('newIdempotencyKey gives 128 random bits as hex, new each time', () => {
  const a = newIdempotencyKey(), b = newIdempotencyKey();
  expect(a).toMatch(/^[0-9a-f]{32}$/);
  expect(a).not.toBe(b);
});
