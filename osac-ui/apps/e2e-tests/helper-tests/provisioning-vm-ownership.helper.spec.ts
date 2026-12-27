import { expect, test } from '@playwright/test';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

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

const emptyList = '<h2>No virtual machines found</h2>';

const detailsPage = (name: string, extra = ''): string => `
  <h1 class="pf-v6-c-title">${name}</h1>
  ${extra}
`;

/** The mock CLI only scripts the tenant and VM name used below. */
const ownership: ProvisioningVmOwnership = {
  tenantName: 'test-tenant',
  vmName: 'test-vm',
  vmId: 'this-run-id',
  createdAt: '2026-12-16T00:00:00.000Z',
};

const inheritedCliPath = process.env.OSAC_CLI_PATH;
const inheritedCliConfig = process.env.OSAC_CLI_CONFIG;
const inheritedOwnershipFile = process.env.OSAC_PROVISIONING_VM_OWNERSHIP_FILE;

// Each test writes to its own store, so the helper suite can never rewrite or
// delete the record a real run keeps for its teardown.
let ownershipDirectory = '';

test.beforeEach(async () => {
  delete process.env.OSAC_CLI_CONFIG;
  delete process.env.OSAC_CLI_TEST_OUTPUT;
  delete process.env.OSAC_CLI_TEST_FAIL;
  process.env.OSAC_CLI_PATH = fileURLToPath(new URL('./mock-osac.sh', import.meta.url));
  ownershipDirectory = await mkdtemp(path.join(tmpdir(), 'osac-ownership-helper-'));
  process.env.OSAC_PROVISIONING_VM_OWNERSHIP_FILE = path.join(ownershipDirectory, 'ownership.json');
});

test.afterEach(async () => {
  if (inheritedCliPath === undefined) {
    delete process.env.OSAC_CLI_PATH;
  } else {
    process.env.OSAC_CLI_PATH = inheritedCliPath;
  }
  if (inheritedCliConfig !== undefined) {
    process.env.OSAC_CLI_CONFIG = inheritedCliConfig;
  }
  if (inheritedOwnershipFile === undefined) {
    delete process.env.OSAC_PROVISIONING_VM_OWNERSHIP_FILE;
  } else {
    process.env.OSAC_PROVISIONING_VM_OWNERSHIP_FILE = inheritedOwnershipFile;
  }
  delete process.env.OSAC_CLI_TEST_OUTPUT;
  delete process.env.OSAC_CLI_TEST_FAIL;
  if (ownershipDirectory) {
    await rm(ownershipDirectory, { force: true, recursive: true });
    ownershipDirectory = '';
  }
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
    return route.fulfill({ body: listPage(emptyList), contentType: 'text/html' });
  });

  expect(await deleteRecordedProvisioningVm(page, undefined, flow)).toBe('unrecorded');
  expect(requests).toBe(0);
});

test('reports absence without opening the VM page when the API returns no instance', async ({
  page,
}) => {
  // The real CLI answers a missing instance with success and an empty list.
  process.env.OSAC_CLI_TEST_OUTPUT = '[]';
  let requests = 0;
  await page.route('**/vms**', (route) => {
    requests += 1;
    return route.fulfill({ body: listPage(emptyList), contentType: 'text/html' });
  });

  await writeProvisioningVmOwnership(ownership);
  expect(await deleteRecordedProvisioningVm(page, ownership, flow)).toBe('absent');
  expect(requests).toBe(0);
  expect(await readProvisioningVmOwnership()).toBeUndefined();
});

test('keeps the record when the CLI fails instead of reporting absence', async ({ page }) => {
  test.setTimeout(20_000);
  // A timeout, an expired session or a connection error is not a deletion.
  process.env.OSAC_CLI_TEST_FAIL = '1';
  let requests = 0;
  await page.route('**/vms**', (route) => {
    requests += 1;
    return route.fulfill({ body: listPage(emptyList), contentType: 'text/html' });
  });

  await writeProvisioningVmOwnership(ownership);
  await expect(deleteRecordedProvisioningVm(page, ownership, flow)).rejects.toThrow(
    "Get compute instance 'test-vm'",
  );
  expect(requests).toBe(0);
  expect(await readProvisioningVmOwnership()).toEqual(ownership);
});

test('leaves a same-named VM from another run alone', async ({ page }) => {
  test.setTimeout(20_000);
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({ id: 'another-run-id' });
  let pageLoads = 0;
  await page.route('**/vms**', (route) => {
    pageLoads += 1;
    return route.fulfill({ body: listPage(emptyList), contentType: 'text/html' });
  });

  await writeProvisioningVmOwnership(ownership);
  expect(await deleteRecordedProvisioningVm(page, ownership, flow)).toBe('foreign');
  // The VM is never opened, so no delete action can be attempted.
  expect(pageLoads).toBe(0);
  expect(await readProvisioningVmOwnership()).toBeUndefined();
});

test('keeps the record when the instance cannot be opened by ID', async ({ page }) => {
  test.setTimeout(30_000);
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({ id: 'this-run-id' });
  // The API reports the instance, but the details route renders something else.
  await page.route('**/vms/this-run-id', (route) =>
    route.fulfill({ body: detailsPage('other-vm'), contentType: 'text/html' }),
  );

  await writeProvisioningVmOwnership(ownership);
  expect(await deleteRecordedProvisioningVm(page, ownership, flow)).toBe('unverified');
  expect(await readProvisioningVmOwnership()).toEqual(ownership);
});

test('deletes the instance this run recorded', async ({ page }) => {
  test.setTimeout(30_000);
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({ id: 'this-run-id' });
  await page.route('**/vms/this-run-id', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: detailsPage(
        'test-vm',
        `<button onclick="document.getElementById('confirm').hidden = false">Delete</button>
         <div id="confirm" role="dialog" aria-labelledby="delete-confirm-title" hidden>
           <h2 id="delete-confirm-title">Delete test-vm?</h2>
           <p>This permanently deletes the compute instance. This action cannot be undone.</p>
           <button onclick="location.assign('/vms?project=')">Delete</button>
         </div>`,
      ),
    }),
  );
  // The list is visited only after the delete is accepted, so from then on the
  // API no longer returns the instance.
  await page.route('**/vms?*', (route) => {
    process.env.OSAC_CLI_TEST_OUTPUT = '[]';
    return route.fulfill({ body: listPage(emptyList), contentType: 'text/html' });
  });

  await writeProvisioningVmOwnership(ownership);

  expect(await deleteRecordedProvisioningVm(page, ownership, flow)).toBe('deleted');
  expect(await readProvisioningVmOwnership()).toBeUndefined();
});
