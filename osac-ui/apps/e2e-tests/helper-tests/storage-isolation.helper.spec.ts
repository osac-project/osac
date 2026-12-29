import { type Page, expect, test } from '@playwright/test';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';

import { watchForForeignIds } from '../src/vmaas/storage/storage_isolation';
import { computeApi, volumeApi } from '../src/vmaas/storage/storage_vm_ownership';

/**
 * Regression tests for the TC-UI-05 passive leak watch, against a mocked
 * tenant API (no cluster). They pin the rule that every captured VM/Volume
 * response body must be readable and free of foreign identifiers: a leak, or
 * a body that cannot be inspected at all, must fail the isolation check.
 *
 * Env-var contract: none. All responses are served by page.route or by a
 * loopback-only HTTP server on 127.0.0.1 that this spec starts and stops.
 */

const origin = 'http://osac.test';

test.use({ baseURL: origin });

const forbidden = ['vm-id-foreign', 'vm-name-foreign', 'volume-id-foreign'];

/** Serve one watched tenant API path with a successful JSON body. */
const serveBody = async (page: Page, pathname: string, body: string): Promise<void> => {
  await page.route(`${origin}${pathname}`, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body }),
  );
};

test('passes when no captured response mentions a foreign identifier', async ({ page }) => {
  await serveBody(page, `${computeApi}/Get`, JSON.stringify({ object: { id: 'vm-id-own' } }));
  const watch = watchForForeignIds(page, forbidden);
  await page.goto(`${computeApi}/Get`);
  watch.stop();
  await expect(watch.assertNoLeaks()).resolves.toBeUndefined();
});

const leaks: [string, string, string][] = [
  [
    'the foreign VM name',
    `${computeApi}/List`,
    JSON.stringify({ items: [{ name: 'vm-name-foreign' }] }),
  ],
  ['the foreign VM id', `${computeApi}/Get`, JSON.stringify({ object: { id: 'vm-id-foreign' } })],
  [
    'the foreign volume id',
    `${volumeApi}/Get`,
    JSON.stringify({ object: { id: 'volume-id-foreign' } }),
  ],
];

for (const [title, pathname, body] of leaks) {
  test(`throws when a captured body mentions ${title}`, async ({ page }) => {
    await serveBody(page, pathname, body);
    const watch = watchForForeignIds(page, forbidden);
    await page.goto(pathname);
    watch.stop();
    await expect(watch.assertNoLeaks()).rejects.toThrow(
      /could not be inspected or exposed another tenant/,
    );
  });
}

test('treats a response body that cannot be read as a leak', async ({ page }) => {
  // A loopback server that answers the tenant API with HTTP 200 headers but
  // closes the connection before the announced body arrives: the browser
  // sees a successful response whose body cannot be read, which is the
  // production shape of an unreadable body. The page itself is served from
  // the same origin, so the failing request is a plain same-origin fetch.
  const server = createServer((request, response) => {
    if (request.url === '/') {
      response.writeHead(200, { 'Content-Type': 'text/html', Connection: 'close' });
      response.end('<html><body></body></html>');
      return;
    }
    response.writeHead(200, {
      'Content-Type': 'application/json',
      'Content-Length': '1024',
      Connection: 'close',
    });
    response.end('{"object"');
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const { port } = server.address() as AddressInfo;
  const serverOrigin = `http://127.0.0.1:${port}`;
  try {
    await page.goto(serverOrigin);
    const watch = watchForForeignIds(page, forbidden);
    // The fetch itself fails on the truncated body; the response event has
    // already fired, and its unreadable body must count as a leak.
    await page.evaluate(
      (url) => fetch(url).catch(() => 'failed'),
      `${serverOrigin}${volumeApi}/Get`,
    );
    watch.stop();
    await expect(watch.assertNoLeaks()).rejects.toThrow(
      /could not be inspected or exposed another tenant/,
    );
  } finally {
    // Drop any socket the browser still holds so close() cannot hang.
    server.closeAllConnections();
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});

test('stops capturing once stop() removes the listener', async ({ page }) => {
  await serveBody(page, `${computeApi}/Get`, JSON.stringify({ object: { id: 'vm-id-own' } }));
  const watch = watchForForeignIds(page, forbidden);
  await page.goto(`${computeApi}/Get`);
  watch.stop();
  // A later response that leaks must not be captured: the listener is gone,
  // so the watch's verdict only covers what was captured before stop().
  await serveBody(page, `${computeApi}/List`, JSON.stringify({ items: [{ id: 'vm-id-foreign' }] }));
  await page.goto(`${computeApi}/List`);
  await expect(watch.assertNoLeaks()).resolves.toBeUndefined();
});
