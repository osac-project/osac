import { expect, test } from '@playwright/test';

import { assertStorageAccessDenied } from '../src/vmaas/storage/storage_denial';

// Unit coverage for the cross-tenant denial checker used by the TC-UI-05
// isolation test. These run without a deployment; the deployed journey only
// reuses the same helper against real Connect responses.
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

// Addresses the review finding that a denial reduced to its status and code
// can still leak foreign data through nested fields: the checker must reject
// any body containing a foreign identifier, not just ones with an `object`.
test('checks the entire denied Volume response for foreign identifiers', () => {
  const foreign = ['other-vm-id', 'other-vm-name', 'other-volume-id', 'other-volume-id-2'];
  const requestedId = 'other-volume-id';
  expect(() =>
    assertStorageAccessDenied(
      404,
      '{"code":"not_found","message":"object with identifier \'other-volume-id\' not found"}',
      requestedId,
      foreign,
    ),
  ).not.toThrow();
  for (const body of [
    '{"code":"permission_denied","details":{"volumeId":"other-volume-id"}}',
    '{"code":"permission_denied","details":{"name":"other-vm-name"}}',
    '{"code":"permission_denied","object":null}',
  ]) {
    expect(() => assertStorageAccessDenied(403, body, requestedId, foreign)).toThrow();
  }
});
