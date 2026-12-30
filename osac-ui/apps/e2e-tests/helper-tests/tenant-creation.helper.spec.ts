import { expect, test } from '@playwright/test';
import { randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import {
  createTenant,
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../libs/test-utils/src/tenants.page';
import {
  getTenantSshKeyForCleanup,
  markSshKeyCreationStarted,
  readTenantRunState,
  removeSshKeyRunState,
  removeTenantRunState,
  writeSshKeyRunState,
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
    route.fulfill({
      contentType: 'text/html',
      body: '<a href="/admin/tenants/tenant-owned/credentials">Credentials</a>',
    }),
  );
  let visitedCredentials = false;
  await page.route('**/admin/tenants/tenant-owned/credentials', (route) => {
    visitedCredentials = true;
    return route.fulfill({ contentType: 'text/html', body: '<p>Unable to load credentials</p>' });
  });
  try {
    page.setDefaultTimeout(1_000);
    await page.goto('/tenant-create');
    await expect(
      createTenant(page, tenantName, (tenant) => writeTenantRunState(runId, tenant)),
    ).rejects.toThrow(/Reveal values/);
    expect(visitedCredentials).toBe(true);
    await expect(readTenantRunState(runId)).resolves.toEqual({
      id: tenantName,
      creationTimestamp,
      sshKeyCreationStarted: false,
    });
  } finally {
    await removeTenantRunState(runId);
    await context.close();
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    );
  }
});

test('reads tenant credentials from the credentials page', async ({ browser }) => {
  const tenantName = 'tenant-separate';
  const creationTimestamp = '2026-01-01T12:00:00Z';
  const credentialsDir = await mkdtemp(join(tmpdir(), 'osac-tenant-helper-'));
  const previousDir = process.env.OSAC_E2E_CREDENTIALS_DIR;
  process.env.OSAC_E2E_CREDENTIALS_DIR = credentialsDir;
  const server = createServer((_request, response) => {
    response.writeHead(200, { 'Content-Type': 'application/json' });
    response.end(JSON.stringify({ object: { id: tenantName, metadata: { creationTimestamp } } }));
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const port = (server.address() as AddressInfo).port;
  const context = await browser.newContext({ baseURL: `http://127.0.0.1:${port}` });
  const page = await context.newPage();
  const credentials = `<button onclick="this.textContent = this.textContent === 'Reveal values' ? 'Hide values' : 'Reveal values'">Reveal values</button>
      <label>Username<input value="${tenantName}-osac-break-glass"></label>
      <label>Password<input value="test-password"></label>`;
  await page.route('**/tenant-create', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<label>Tenant name<input></label><label>External billing ID<input></label>
          <button>Next</button><button id="register">Register tenant</button>
          <script>document.getElementById('register').onclick = () =>
            fetch('/api/fulfillment/osac.private.v1.Tenants/Create', { method: 'POST' });</script>`,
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
  await page.route(`**/admin/tenants/${tenantName}`, (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<div id="credentials"></div><script>
          setTimeout(() => { document.getElementById('credentials').innerHTML = '<a href="/admin/tenants/${tenantName}/credentials">Credentials</a>'; }, 5_500);
        </script>`,
    }),
  );
  await page.route(`**/admin/tenants/${tenantName}/credentials`, (route) =>
    route.fulfill({ contentType: 'text/html', body: credentials }),
  );
  try {
    await page.goto('/tenant-create');
    await createTenant(page, tenantName, async () => {});
    await expect(readTenantCredentials(tenantCredentialsFilePath(tenantName))).resolves.toEqual({
      username: `${tenantName}-osac-break-glass`,
      password: 'test-password',
    });
  } finally {
    await context.close();
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    );
    if (previousDir === undefined) {
      delete process.env.OSAC_E2E_CREDENTIALS_DIR;
    } else {
      process.env.OSAC_E2E_CREDENTIALS_DIR = previousDir;
    }
    await rm(credentialsDir, { recursive: true, force: true });
  }
});

test('only a recorded pre-key failure can skip SSH-key cleanup', async () => {
  const runId = randomBytes(8).toString('hex');
  const tenant = { id: 'tenant-owned', creationTimestamp: '2026-01-01T12:00:00Z' };
  const key = {
    id: 'key-owned',
    name: 'key',
    tenant: tenant.id,
    project: '',
    projectName: 'Root',
    creationTimestamp: tenant.creationTimestamp,
  };
  try {
    await writeTenantRunState(runId, tenant);
    const before = await readTenantRunState(runId);
    if (!before) {
      throw new Error('Tenant state was not recorded.');
    }
    await expect(getTenantSshKeyForCleanup(runId, before)).resolves.toBeUndefined();
    await expect(getTenantSshKeyForCleanup(runId, tenant)).rejects.toThrow('ownership');

    await markSshKeyCreationStarted(runId);
    const started = await readTenantRunState(runId);
    if (!started) {
      throw new Error('Tenant state was not recorded.');
    }
    expect(started.sshKeyCreationStarted).toBe(true);
    await expect(getTenantSshKeyForCleanup(runId, started)).rejects.toThrow('ownership');
    await writeSshKeyRunState(runId, { ...key, tenant: 'other-tenant' });
    await expect(getTenantSshKeyForCleanup(runId, started)).rejects.toThrow('ownership');
    await writeSshKeyRunState(runId, key);
    await expect(getTenantSshKeyForCleanup(runId, started)).resolves.toEqual(key);
  } finally {
    await removeSshKeyRunState(runId);
    await removeTenantRunState(runId);
  }
});
