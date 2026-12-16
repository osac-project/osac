import { expect, test } from '@playwright/test';

import {
  type ProvisioningVmOwnership,
  deleteRecordedProvisioningVm,
  isOwnedProvisioningVm,
  readProvisioningVmOwnership,
  removeProvisioningVmOwnership,
  writeProvisioningVmOwnership,
} from '../src/vmaas/provisioning_vm_ownership';

const flow = 'provisioning-vm-ownership';

const listPage = (body: string): string => `
  <h1>Virtual machines</h1>
  <button id="list-view" aria-pressed="true">List</button>
  ${body}
`;

const vmTable = (withVm: boolean, href = '/vms/vm-1'): string => `
  <table role="grid" aria-label="Virtual machines"><tbody>
    ${withVm ? `<tr><td data-label="Name"><a href="${href}">test-vm</a></td></tr>` : ''}
  </tbody></table>
`;

const ownership: ProvisioningVmOwnership = {
  tenantName: 'tenant-test',
  vmName: 'test-vm',
  vmId: 'this-run-id',
  createdAt: '2026-12-16T00:00:00.000Z',
};

test.beforeEach(async () => {
  delete process.env.OSAC_E2E_INSTANCE;
  await removeProvisioningVmOwnership();
});

test.afterEach(async () => {
  await removeProvisioningVmOwnership();
});

test('records and clears the instance the run created', async () => {
  expect(await readProvisioningVmOwnership()).toBeUndefined();
  await writeProvisioningVmOwnership(ownership);
  expect(await readProvisioningVmOwnership()).toEqual(ownership);
  await removeProvisioningVmOwnership();
  expect(await readProvisioningVmOwnership()).toBeUndefined();
});

test('matches ownership on the compute instance ID only', () => {
  expect(isOwnedProvisioningVm(ownership, { id: 'this-run-id' })).toBe(true);
  expect(isOwnedProvisioningVm(ownership, { id: 'another-run-id' })).toBe(false);
});

test('does nothing when this run recorded no instance', async ({ page }) => {
  let requests = 0;
  await page.route('**/vms**', (route) => {
    requests += 1;
    return route.fulfill({ body: listPage(vmTable(true)), contentType: 'text/html' });
  });

  expect(await deleteRecordedProvisioningVm(page, undefined, flow)).toBe('unrecorded');
  expect(requests).toBe(0);
});

test('leaves a same-named VM from another run alone', async ({ page }) => {
  test.setTimeout(20_000);
  await page.route('**/vms?*', (route) =>
    route.fulfill({ body: listPage(vmTable(true)), contentType: 'text/html' }),
  );
  await page.route('**/vms', (route) =>
    route.fulfill({ body: listPage(vmTable(true)), contentType: 'text/html' }),
  );
  // The details route carries a different instance ID than the recorded one.
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<h1 class="pf-v6-c-title">test-vm</h1>
        <button onclick="window.deleted = (window.deleted ?? 0) + 1">Delete</button>`,
    }),
  );
  const deleted = () =>
    page.evaluate(() => (window as unknown as Record<string, number>).deleted ?? 0);

  await writeProvisioningVmOwnership(ownership);
  expect(await deleteRecordedProvisioningVm(page, ownership, flow)).toBe('foreign');
  expect(await deleted()).toBe(0);
  // The stale record is cleared so a later run cannot inherit it.
  expect(await readProvisioningVmOwnership()).toBeUndefined();
});

test('deletes the instance this run recorded', async ({ page }) => {
  test.setTimeout(30_000);
  let listLoads = 0;
  await page.route('**/vms?*', (route) => {
    listLoads += 1;
    return route.fulfill({
      body: listPage(
        listLoads <= 1 ? vmTable(true, '/vms/this-run-id') : '<h2>No virtual machines found</h2>',
      ),
      contentType: 'text/html',
    });
  });
  await page.route('**/vms', (route) =>
    route.fulfill({ body: listPage(vmTable(true)), contentType: 'text/html' }),
  );
  // The details route carries the recorded instance ID, so cleanup may proceed.
  await page.route('**/vms/this-run-id', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<h1 class="pf-v6-c-title">test-vm</h1>
        <button onclick="document.getElementById('confirm').hidden = false">Delete</button>
        <div id="confirm" role="dialog" aria-labelledby="delete-confirm-title" hidden>
          <h2 id="delete-confirm-title">Delete test-vm?</h2>
          <p>This permanently deletes the compute instance. This action cannot be undone.</p>
          <button onclick="location.assign('/vms?project=')">Delete</button>
        </div>`,
    }),
  );
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: '<h1 class="pf-v6-c-title">test-vm</h1>',
    }),
  );

  await writeProvisioningVmOwnership(ownership);
  expect(await deleteRecordedProvisioningVm(page, ownership, flow)).toBe('deleted');
  expect(await readProvisioningVmOwnership()).toBeUndefined();
});
