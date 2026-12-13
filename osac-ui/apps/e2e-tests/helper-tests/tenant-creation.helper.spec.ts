import { expect, test } from '@playwright/test';
import { randomBytes } from 'node:crypto';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';

import { createTenant } from '../../../libs/test-utils/src/tenants.page';
import {
  readTenantRunState,
  removeTenantRunState,
  writeTenantRunState,
} from '../src/shared/run_state';

test('records the created tenant before a credentials page failure', async ({ browser }) => {
  const tenantName = 'tenant-owned';
  const creationTimestamp = '2026-01-01T12:00:00Z';
  const runId = randomBytes(8).toString('hex');
  const server = createServer((_request, response) => {
    response.writeHead(200, { 'Content-Type': 'application/json' });
    response.end(JSON.stringify({ object: { id: tenantName, metadata: { creationTimestamp } } }));
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const port = (server.address() as AddressInfo).port;
  const context = await browser.newContext({ baseURL: `http://127.0.0.1:${port}` });
  const page = await context.newPage();
  await page.route('**/tenant-create', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<label>Tenant name<input></label>
        <label>External billing ID<input></label>
        <button>Next</button><button id="register">Register tenant</button>
        <script>
          document.getElementById('register').onclick = async () => {
            await fetch('/api/fulfillment/osac.private.v1.Tenants/Create', { method: 'POST' });
          };
        </script>`,
    }),
  );
  await page.route('**/api/fulfillment/osac.private.v1.Tenants/Create', (route) =>
    route.fulfill({ json: { object: { id: tenantName, metadata: { creationTimestamp } } } }),
  );
  await page.route('**/admin/tenants', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<h1>Tenants</h1><button id="list-view" aria-pressed="true">List</button>
        <table role="grid" aria-label="Tenants"><tbody><tr>
        <td data-label="Tenant">${tenantName}</td><td data-label="Status">Synced</td>
        </tr></tbody></table>`,
    }),
  );
  await page.route('**/admin/tenants/tenant-owned', (route) =>
    route.fulfill({ contentType: 'text/html', body: '<p>Unable to load credentials</p>' }),
  );
  try {
    page.setDefaultTimeout(1_000);
    await page.goto('/tenant-create');
    await expect(
      createTenant(page, tenantName, (tenant) => writeTenantRunState(runId, tenant)),
    ).rejects.toThrow(/Reveal values/);
    await expect(readTenantRunState(runId)).resolves.toEqual({ id: tenantName, creationTimestamp });
  } finally {
    await removeTenantRunState(runId);
    await context.close();
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    );
  }
});
