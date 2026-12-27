import { expect, test } from '@playwright/test';

import { assertStorageAccessDenied } from '../src/vmaas/storage/storage_denial';

test('requires a Connect denial without foreign VM or volume data', () => {
  const foreign = ['other-vm-id', 'other-vm-name', 'other-volume-id'];
  const requestedId = foreign[0];
  expect(() =>
    assertStorageAccessDenied(403, '{"code":"permission_denied"}', requestedId, foreign),
  ).not.toThrow();
  expect(() =>
    assertStorageAccessDenied(404, '{"code":"not_found"}', requestedId, foreign),
  ).not.toThrow();
  expect(() =>
    assertStorageAccessDenied(
      404,
      '{"code":"not_found","message":"object with identifier \'other-vm-id\' not found"}',
      requestedId,
      foreign,
    ),
  ).not.toThrow();
  for (const [status, body] of [
    [404, '<html>not found</html>'],
    [403, '{"code":"not_found"}'],
    [403, '{"code":"permission_denied","object":null}'],
    [403, '{"code":"permission_denied","details":{"vm":"other-vm-id"}}'],
    [403, '{"code":"permission_denied","message":"other-volume-id"}'],
    [
      404,
      '{"code":"not_found","message":"object with identifier \'other-vm-id\' not found","details":{"vm":"other-vm-id"}}',
    ],
    [
      404,
      '{"code":"not_found","message":"object with identifier \'other-vm-id\' not found: other-vm-name"}',
    ],
    [404, '{"code":"not_found","message":"object with identifier \'other-volume-id\' not found"}'],
  ] as const) {
    expect(() => assertStorageAccessDenied(status, body, requestedId, foreign)).toThrow();
  }
});
