import type { Page } from '@playwright/test';

/**
 * Canned API responses and fake pages for hermetic helper tests. The
 * helpers under test call page.request.post against Connect endpoints,
 * which page.route interception cannot mock, so a test passes a minimal
 * fake page whose request context resolves a canned response instead of
 * launching a browser. A body that is a rejected promise simulates a
 * response whose JSON cannot be parsed.
 */

/** A canned API response for a fake page's request context. */
export const apiResponse = (status: number, body: unknown) => ({
  ok: () => status >= 200 && status < 300,
  status: () => status,
  json: () => Promise.resolve(body),
  dispose: async () => {},
});

/** A fake page whose single request call resolves a canned response. */
export const fakeApiPage = (status: number, body: unknown): Page =>
  ({
    url: () => 'http://example.test/vms',
    request: { post: () => Promise.resolve(apiResponse(status, body)) },
  }) as unknown as Page;
