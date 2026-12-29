import { type Page, expect, test } from '@playwright/test';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import {
  type VmOwnership,
  computeApi,
  deleteOwnedVm,
  findVm,
  recordVm,
} from '../src/vmaas/storage/storage_vm_ownership';

/**
 * Regression tests for the storage suite's run-owned VM lookup and cleanup,
 * against a mocked tenant API and VM details page (no cluster). They pin the
 * rule that only a verified `not_found` counts as a deleted VM: an error, a
 * `null` body or a VM that is still present must never be recorded as deleted.
 */

const origin = 'http://osac.test';
const vmId = 'vm-id-1';
const vmName = 'vm-a';
const tenant = 'tenant-a';

test.use({ baseURL: origin });

interface ApiResponse {
  status: number;
  body: string;
}

const present: ApiResponse = {
  status: 200,
  body: JSON.stringify({ object: { id: vmId, metadata: { name: vmName, tenant } } }),
};
const notFound: ApiResponse = {
  status: 404,
  body: JSON.stringify({
    code: 'not_found',
    message: `object with identifier '${vmId}' not found`,
  }),
};

let journalDirectory = '';

test.beforeEach(async () => {
  journalDirectory = await mkdtemp(path.join(tmpdir(), 'osac-storage-vm-cleanup-'));
});

test.afterEach(async () => {
  await rm(journalDirectory, { recursive: true, force: true });
});

/**
 * Serve the tenant VM Get call from a script (the last response repeats) and
 * make every VM details page load without the VM's title, like the app's
 * not-found state: the page stays on the app origin, so the API can still be
 * rechecked, and the details assertion fails on its own timeout. Returns how
 * often Get was called.
 */
const mockTenantApi = async (page: Page, script: ApiResponse[]): Promise<() => number> => {
  let calls = 0;
  await page.route(`${origin}/**`, async (route) => {
    const { pathname } = new URL(route.request().url());
    if (pathname === `${computeApi}/Get`) {
      const response = script[Math.min(calls, script.length - 1)];
      calls += 1;
      await route.fulfill({ ...response, contentType: 'application/json' });
    } else if (pathname.startsWith('/vms/')) {
      await route.fulfill({
        contentType: 'text/html',
        body: '<html><body><h2>Virtual machine not found</h2></body></html>',
      });
    } else {
      await route.fulfill({ contentType: 'text/html', body: '<html><body></body></html>' });
    }
  });
  await page.goto('/');
  return () => calls;
};

/** A journaled VM this run created, whose ownership metadata matches `present`. */
const ownedVm = async (page: Page): Promise<VmOwnership> => {
  const record: VmOwnership = {
    page,
    vmName,
    vmId,
    tenant,
    expectedTenant: tenant,
    project: '',
    path: path.join(journalDirectory, `${vmName}-ownership.json`),
    submitted: true,
    state: 'create-pending',
  };
  await recordVm(record, 'created', true);
  return record;
};

const journalState = async (record: VmOwnership): Promise<string> =>
  (JSON.parse(await readFile(record.path, 'utf8')) as { state: string }).state;

test.describe('findVm', () => {
  test('returns the VM the API reports', async ({ page }) => {
    await mockTenantApi(page, [present]);
    await expect(findVm(page, vmId)).resolves.toMatchObject({ id: vmId });
  });

  test('reports absence only for a verified not_found', async ({ page }) => {
    await mockTenantApi(page, [notFound]);
    await expect(findVm(page, vmId)).resolves.toBeUndefined();
  });

  const unverifiable: [string, ApiResponse, RegExp][] = [
    [
      'a 404 without the not_found code',
      { status: 404, body: JSON.stringify({ code: 'permission_denied' }) },
      /absence could not be verified/,
    ],
    [
      'a 404 that still carries an object',
      { status: 404, body: JSON.stringify({ code: 'not_found', object: { id: vmId } }) },
      /absence could not be verified/,
    ],
    ['a 404 with a null body', { status: 404, body: 'null' }, /unexpected response body/],
    ['a 404 with a non-JSON body', { status: 404, body: '<html>' }, /unexpected response body/],
    ['an HTTP 200 with a null body', { status: 200, body: 'null' }, /unexpected response body/],
    ['an HTTP 200 with an array body', { status: 200, body: '[]' }, /unexpected response body/],
    [
      'a different VM',
      { status: 200, body: JSON.stringify({ object: { id: 'other' } }) },
      /did not return the requested VM/,
    ],
    ['an HTTP 500', { status: 500, body: '{}' }, /HTTP 500/],
  ];
  for (const [title, response, message] of unverifiable) {
    test(`never treats ${title} as an absence`, async ({ page }) => {
      await mockTenantApi(page, [response]);
      await expect(findVm(page, vmId)).rejects.toThrow(message);
    });
  }
});

test.describe('deleteOwnedVm when the details page cannot load', () => {
  // Each case waits out the details assertion's own 15s timeout; run them
  // side by side so the file takes about one wait, not three.
  test.describe.configure({ mode: 'parallel' });

  test('records the deletion when the API then verifies not_found', async ({ page }) => {
    const getCalls = await mockTenantApi(page, [present, notFound]);
    const record = await ownedVm(page);
    await deleteOwnedVm(record);
    // The first Get found the VM; the recheck after the page failure verified it gone.
    expect(getCalls()).toBe(2);
    expect(record.state).toBe('deleted');
    expect(await journalState(record)).toBe('deleted');
  });

  test('keeps failing cleanup while the VM is still present', async ({ page }) => {
    const getCalls = await mockTenantApi(page, [present, present]);
    const record = await ownedVm(page);
    await expect(deleteOwnedVm(record)).rejects.toThrow();
    expect(getCalls()).toBe(2);
    expect(record.state).toBe('created');
    expect(await journalState(record)).toBe('created');
  });

  test('keeps failing cleanup when the API cannot verify the absence', async ({ page }) => {
    await mockTenantApi(page, [present, { status: 500, body: '{}' }]);
    const record = await ownedVm(page);
    await expect(deleteOwnedVm(record)).rejects.toThrow(/HTTP 500/);
    expect(record.state).toBe('created');
    expect(await journalState(record)).toBe('created');
  });
});
