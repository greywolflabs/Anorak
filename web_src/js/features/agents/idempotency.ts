// newIdempotencyKey is a fresh key for one user action, retried with the same key until it gets an answer. It uses
// getRandomValues, which a page served over plain HTTP has too, unlike crypto.randomUUID.
export function newIdempotencyKey(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('');
}
