/**
 * Shared API-access patterns for the storage suite's public/private Connect
 * endpoints.
 *
 * Requests go through the browser session so cookies and origin match a real
 * client. Bodies are parsed strictly — a Connect response must be a JSON
 * object, never a null, array or scalar — so a malformed body can be
 * mistaken neither for a resource nor for an absence. The module also owns
 * the suite's one absence rule (waitForVerifiedAbsence): only a 404 whose
 * body carries the Connect `not_found` code and no object proves a resource
 * is gone, so every cleanup path decides absence the same way.
 *
 * Consumed by storage_vm_ownership and storage_tenant_fixture; the body and
 * absence rules are pinned by helper-tests/storage-vm-cleanup.helper.spec.ts.
 */

import { type Page, expect } from '@playwright/test';

/**
 * Parse a Connect JSON body and require an object. A `null`, array, scalar
 * or non-JSON body is an error, so it can never be mistaken for a resource or
 * for an absence. The error never repeats the body text.
 */
export const parseConnectObject = (body: string): Record<string, unknown> => {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    throw new Error('The tenant public API returned an unexpected response body.');
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    throw new Error('The tenant public API returned an unexpected response body.');
  }
  return parsed as Record<string, unknown>;
};

/**
 * Require that a 404 body is a verified absence: it must carry the Connect
 * `not_found` code and no object. Any other 404 (a permission error, a proxy
 * page, a body that still holds the resource) is an error, never a deletion.
 */
export const assertVerifiedNotFound = (body: string, label: string): void => {
  const parsed = parseConnectObject(body);
  if (parsed.code !== 'not_found' || 'object' in parsed) {
    throw new Error(`${label} absence could not be verified.`);
  }
};

/**
 * Poll a Get endpoint until it answers with a verified not_found — the only
 * accepted proof that a resource is gone. A 404 without the Connect
 * `not_found` code, a 404 that still carries an object, or any other status
 * fails the poll: an error must never be mistaken for a deletion.
 */
export const waitForVerifiedAbsence = async (
  page: Page,
  servicePath: string,
  id: string,
  label: string,
  timeout = 300_000,
): Promise<void> => {
  const url = new URL(servicePath, page.url()).href;
  await expect
    .poll(
      async () => {
        const response = await page.request.post(url, {
          data: { id },
          headers: { 'Connect-Protocol-Version': '1' },
        });
        try {
          // Only 200 (still present) and 404 (candidate absence) are valid
          // answers; anything else is an error, not progress.
          if (response.status() !== 200 && response.status() !== 404) {
            throw new Error(`${label} verification returned HTTP ${response.status()}.`);
          }
          // A 404 counts only when its body verifies the absence.
          if (response.status() === 404) {
            assertVerifiedNotFound(await response.text(), label);
          }
          return response.status();
        } finally {
          await response.dispose();
        }
      },
      { message: `Wait for ${label} to be deleted`, timeout, intervals: [1_000, 2_000, 5_000] },
    )
    .toBe(404);
};
