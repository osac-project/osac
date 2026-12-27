import { expect, test } from '@playwright/test';

import { assertStorageAccessDenied } from '../src/vmaas/storage/storage_denial';

test('requires a Connect denial without foreign VM or volume data', () => {
  const foreign = ['other-vm-id', 'other-vm-name', 'other-volume-id'];
  expect(() =>
    assertStorageAccessDenied(403, '{"code":"permission_denied"}', foreign),
  ).not.toThrow();
  expect(() => assertStorageAccessDenied(404, '{"code":"not_found"}', foreign)).not.toThrow();
  for (const [status, body] of [
    [404, '<html>not found</html>'],
    [403, '{"code":"not_found"}'],
    [403, '{"code":"permission_denied","object":null}'],
    [403, '{"code":"permission_denied","details":{"vm":"other-vm-id"}}'],
    [403, '{"code":"permission_denied","message":"other-volume-id"}'],
  ] as const) {
    expect(() => assertStorageAccessDenied(status, body, foreign)).toThrow();
  }
});
