import { type Page, expect } from '@playwright/test';

/**
 * Shared API-access patterns for the storage suite's public/private Connect
 * endpoints, reached through the browser session so cookies and origin match
 * a real client.
 */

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
          if (response.status() !== 200 && response.status() !== 404) {
            throw new Error(`${label} verification returned HTTP ${response.status()}.`);
          }
          if (response.status() === 404) {
            const body: unknown = await response.json().catch(() => null);
            if (
              typeof body !== 'object' ||
              body === null ||
              !('code' in body) ||
              body.code !== 'not_found' ||
              'object' in body
            ) {
              throw new Error(`${label} absence could not be verified.`);
            }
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
