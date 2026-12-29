import {
  type Browser,
  type BrowserContext,
  type Page,
  type Response,
  expect,
  test,
} from '@playwright/test';
import { randomUUID } from 'node:crypto';
import { rename, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import { assertStorageAccessDenied } from './storage_denial';
import { getStorageFixtureSettings, getStorageUserConfig } from './storage_env';
import { storageBlockedReason, storagePrerequisitesBlocked } from './storage_prerequisites';
import { StorageTenantFixture } from './storage_tenant_fixture';
import { VmCreatePage, VmDetailsPage } from '../../../../../libs/locators/vms';
import {
  launchCatalogItem,
  openCatalogItemDetails,
} from '../../../../../libs/test-utils/src/catalog.page';
import { connectPost } from '../../../../../libs/test-utils/src/general/connect';
import { selectOption } from '../../../../../libs/test-utils/src/general/form_controls';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';
import { openCatalogPage } from '../../../../../libs/test-utils/src/main.page';
import {
  confirmVmDeletion,
  deleteVm,
  expectVmDetailsPage,
  isVmDeleting,
  openVmDeleteDialog,
  openVmsPage,
  waitForVmToBeDeleted,
  waitForVmToBeRunning,
} from '../../../../../libs/test-utils/src/vms.page';

/**
 * VM Storage UI suite (OSAC-9313).
 *
 * Covers the registered-disks journey of the VM details page against a
 * deployed UI and its tenant public API:
 *
 * - TC-UI-01: the Storage section lists a registered VM's disks with size,
 *   tier and boot indicator, matching the tenant's public API records.
 * - TC-UI-02: the Storage section is read-only and its help dialog explains
 *   the disk lifecycle.
 * - TC-UI-04: six registered disks paginate.
 * - TC-UI-05: tenant B cannot reach tenant A's storage, and vice versa.
 * - TC-UI-06: the delete confirmation states the attached-disk count, cancel
 *   keeps the VM and its storage, and confirm removes the VM. The
 *   zero-registered-volume variant stays Not run until the OSAC-9440
 *   registration-pause fixture can safely hold a VM with no volumes.
 *
 * TC-UI-03 (empty and registration-pending states) is tracked under
 * OSAC-9419 and stays out of this suite on purpose.
 *
 * Every test provisions its own tenant, Keycloak user, SSH key and VM via
 * StorageTenantFixture. afterEach deletes the run's VMs in reverse creation
 * order and then their tenants; when any VM cleanup step is uncertain the
 * tenants are retained and their recovery journals are printed instead of a
 * risky deletion.
 */

const computeApi = '/api/fulfillment/osac.public.v1.ComputeInstances';
const volumeApi = '/api/fulfillment/osac.public.v1.Volumes';
const createPath = `${computeApi}/Create`;
const bootDiskGib = '20';
const additionalDiskGib = '5';
const vmStartupTimeout = 300_000;
const lifecycleTimeout = 600_000;
interface VmOwnership {
  page: Page;
  vmName: string;
  vmId?: string;
  tenant?: string;
  expectedTenant?: string;
  project?: string;
  path: string;
  submitted: boolean;
  state?: 'create-pending' | 'created' | 'deleted';
}

let ownership: VmOwnership[] = [];
let secondContext: BrowserContext | undefined;
let tenants: StorageTenantFixture[] = [];

test.beforeEach(async () => {
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
});

interface ComputeRecord {
  id?: string;
  metadata?: { name?: string; tenant?: string; project?: string };
  status?: {
    volumes?: { diskKey?: string; volumeId?: string }[];
  };
}

interface VolumeRecord {
  id?: string;
  metadata?: { name?: string };
  spec?: { sizeGib?: string; storageTier?: string };
}

const configured = () => getStorageUserConfig();

type StorageConfig = ReturnType<typeof configured> & {
  sshKey?: string;
  tenant?: string;
  sessionReady?: boolean;
};

const prepareConfig = async (
  browser: Browser,
  page: Page,
  config: StorageConfig,
): Promise<StorageConfig> => {
  const settings = getStorageFixtureSettings(config.tier);
  test.skip(
    !settings.baseURL ||
      !settings.adminUsername ||
      !settings.adminPassword ||
      !settings.idpURL ||
      !settings.idpUsername ||
      !settings.idpPassword ||
      !config.catalog ||
      !config.instanceType ||
      !config.diskImage ||
      !config.tier,
    'Automatic tenant setup requires provider and identity-provider credentials and VM prerequisites.',
  );
  const tenant = new StorageTenantFixture(browser, page, settings);
  tenants.push(tenant);
  const credentials = await tenant.setup();
  return {
    ...config,
    ...credentials,
    project: config.project || 'Root',
    sshKey: tenant.sshName,
    tenant: tenant.name,
    sessionReady: true,
  };
};

const readVm = async (page: Parameters<typeof connectPost>[0], id: string) => {
  const response = await connectPost<{ object?: ComputeRecord }>(page, `${computeApi}/Get`, { id });
  if (!response.object || response.object.id !== id) {
    throw new Error('The tenant public API did not return the requested VM.');
  }
  return response.object;
};

/**
 * Get the VM through the tenant session, or undefined when the API verifies it
 * is gone. Absence must be a confirmed not_found response — any other failure
 * propagates so cleanup never mistakes an error for a deletion.
 */
const findVm = async (
  page: Parameters<typeof connectPost>[0],
  id: string,
): Promise<ComputeRecord | undefined> => {
  const result = await page.evaluate(
    async ({ path, id }: { path: string; id: string }) => {
      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), 30_000);
      try {
        const response = await fetch(path, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Connect-Protocol-Version': '1' },
          body: JSON.stringify({ id }),
          signal: controller.signal,
        });
        if (response.status === 404) {
          const body: unknown = await response.json().catch(() => null);
          if (
            typeof body !== 'object' ||
            body === null ||
            !('code' in body) ||
            body.code !== 'not_found' ||
            'object' in body
          ) {
            throw new Error('VM absence could not be verified.');
          }
          return null;
        }
        if (response.status !== 200) {
          throw new Error(`VM Get returned HTTP ${response.status}`);
        }
        return (await response.json()) as { object?: unknown };
      } finally {
        clearTimeout(timer);
      }
    },
    { path: `${computeApi}/Get`, id },
  );
  if (result === null) {
    return undefined;
  }
  const object = (result as { object?: ComputeRecord }).object;
  if (!object || object.id !== id) {
    throw new Error('The tenant public API did not return the requested VM.');
  }
  return object;
};

const recordVm = async (
  record: VmOwnership,
  state: 'create-pending' | 'created' | 'deleted',
  initial = false,
): Promise<void> => {
  const { vmName, vmId, tenant, expectedTenant, project } = record;
  const contents = JSON.stringify({ vmName, vmId, tenant, expectedTenant, project, state });
  if (initial) {
    await writeFile(record.path, contents, { mode: 0o600, flag: 'wx' });
  } else {
    const pending = `${record.path}.${randomUUID()}.pending`;
    await writeFile(pending, contents, { mode: 0o600, flag: 'wx' });
    await rename(pending, record.path);
  }
  // Update the in-memory state only after the journal reflects it. A failed
  // write must leave the record at its previous state, so cleanup retries
  // instead of skipping a VM the journal still holds as created.
  record.state = state;
};

const deleteOwnedVm = async (record: VmOwnership): Promise<void> => {
  const { page } = record;
  if (!record.vmId) {
    if (record.submitted) {
      throw new Error(`VM creation outcome is uncertain; inspect ${record.path} before cleanup.`);
    }
    return;
  }
  if (record.state === 'deleted') {
    // The scenario itself deleted this VM and confirmed its absence; the
    // journal already records the completed deletion.
    return;
  }
  const { vmId, vmName, tenant, expectedTenant, project } = record;
  process.stderr.write(`VM cleanup record: ${record.path}\n`);
  if (!tenant || project === undefined || (expectedTenant && tenant !== expectedTenant)) {
    throw new Error('Created VM ownership metadata is incomplete; cleanup refused.');
  }
  const owned = await findVm(page, vmId);
  if (owned === undefined) {
    // The scenario already completed this deletion but never recorded it, so
    // the journal still holds the VM as created. Record the completed state
    // now and let cleanup finish instead of failing on the missing VM.
    await recordVm(record, 'deleted');
    return;
  }
  if (
    owned.metadata?.name !== vmName ||
    owned.metadata?.tenant !== tenant ||
    (owned.metadata?.project ?? '') !== project
  ) {
    throw new Error('Recorded VM identity did not match; cleanup refused.');
  }
  await page.goto(`/vms/${encodeURIComponent(vmId)}`);
  await expectVmDetailsPage(page, vmName);
  // Clicking Delete while the VM is already Deleting waits for the disabled
  // button until timeout. Wait for verified absence instead.
  if (!(await isVmDeleting(page))) {
    await deleteVm(page, vmName);
  }
  await expect
    .poll(async () => ((await findVm(page, vmId)) === undefined ? 'absent' : 'present'), {
      timeout: 180_000,
      intervals: [1_000, 2_000, 5_000],
    })
    .toBe('absent');
  await recordVm(record, 'deleted');
};

test.afterEach(async () => {
  // Delete this run's VMs newest-first, then their tenants. Any failure keeps
  // the journals (printed to stderr) and retains the tenants for recovery —
  // an uncertain deletion must never be guessed at by name.
  const records = ownership;
  ownership = [];
  const errors: unknown[] = [];
  for (const record of records.reverse()) {
    try {
      await deleteOwnedVm(record);
    } catch (error) {
      errors.push(error);
    }
  }
  const ownedTenants = tenants;
  tenants = [];
  const retainTenants = errors.length > 0;
  for (const tenant of ownedTenants.reverse()) {
    try {
      if (retainTenants) {
        process.stderr.write(`Tenant retained for recovery: ${tenant.journal}\n`);
        await tenant.dispose();
      } else {
        await tenant.cleanup();
      }
    } catch (error) {
      process.stderr.write(`Tenant recovery record: ${tenant.journal}\n`);
      errors.push(error);
    }
  }
  try {
    await secondContext?.close();
  } catch (error) {
    errors.push(error);
  } finally {
    secondContext = undefined;
  }
  if (errors.length) {
    throw new AggregateError(errors, 'One or more run-owned VM cleanup operations failed.');
  }
});

const checkRegisteredStorage = async (
  page: Page,
  additionalDisks: number,
  config: StorageConfig = configured(),
): Promise<{
  vmName: string;
  vmId: string;
  tenant: string;
  volumeIds: string[];
  volumeNames: string[];
}> => {
  // One run-owned VM with `additionalDisks` extra disks. The returned facts
  // (name, ID, tenant, volume IDs) are what the isolation test later treats
  // as private to this tenant.
  const vmName = `storage-e2e-${randomUUID().replace(/-/g, '').slice(0, 16)}`;
  const ownershipFile = path.join(
    process.env.OSAC_STORAGE_E2E_RUN_DIR ?? tmpdir(),
    `${vmName}-ownership.json`,
  );
  const owned: VmOwnership = {
    page,
    vmName,
    expectedTenant: config.tenant,
    path: ownershipFile,
    submitted: false,
  };
  ownership.push(owned);

  {
    // Launch the run's catalog item and fill the create wizard: project, a
    // unique name, optional disk image, instance type, boot disk plus the
    // requested number of additional disks on the configured tier, default
    // networking, and the tenant's SSH public key.
    if (!config.sessionReady) {
      await openAndLogin(page, '/', config.username, config.password, 'tenant_user');
    }
    await openCatalogPage(page);
    await openCatalogItemDetails(page, config.catalog);
    await launchCatalogItem(page, config.catalog);
    await selectOption(page, VmCreatePage.project, config.project, 0, true);
    await page.locator(...VmCreatePage.vmName).fill(vmName);
    await page.getByRole(...VmCreatePage.next).click();

    await expect(page.locator(...VmCreatePage.diskImage)).toBeVisible();
    if (await page.locator(...VmCreatePage.diskImage).isEnabled()) {
      const linuxCard = page
        .getByRole('radiogroup', { name: 'Select guest operating system' })
        .locator('.pf-v6-c-card')
        .filter({ hasText: 'Linux-based guest operating systems' });
      await linuxCard.locator('label.pf-v6-c-radio__label').click();
      await expect(linuxCard.getByText('Selected', { exact: true })).toBeVisible();
      await selectOption(page, VmCreatePage.diskImage, config.diskImage, 0, true);
    }
    await selectOption(page, VmCreatePage.instanceType, config.instanceType);
    await page.getByRole(...VmCreatePage.next).click();
    await page.locator(...VmCreatePage.bootDisk).fill(bootDiskGib);
    await selectOption(page, VmCreatePage.bootStorageTier, config.tier, 0, true);
    for (let index = 0; index < additionalDisks; index += 1) {
      await page.getByRole(...VmCreatePage.addDisk).click();
      await page
        .locator(...VmCreatePage.additionalDiskSize)
        .nth(index)
        .fill(additionalDiskGib);
      await selectOption(page, VmCreatePage.storageTier, config.tier, index, true);
    }
    await page.getByRole(...VmCreatePage.next).click();
    await expect(page.locator(...VmCreatePage.useTenantDefaultNetwork)).toBeChecked();
    await page.getByRole(...VmCreatePage.next).click();
    await selectOption(
      page,
      VmCreatePage.sshPublicKey,
      config.sshKey ?? /^(?!No secret available$).+$/,
      0,
      Boolean(config.sshKey),
    );
    await page.getByRole(...VmCreatePage.next).click();

    // Preserve the unique name even if the server commits but its response is lost.
    await recordVm(owned, 'create-pending', true);
    // The create click and its response are captured as a pair: a click that
    // fails after the request was sent must not be reported as "never
    // submitted", and a lost response must not be reported as success.
    const responsePromise = page
      .waitForResponse(
        (response) =>
          new URL(response.url()).pathname === createPath && response.request().method() === 'POST',
        { timeout: 60_000 },
      )
      .then(
        (response) => ({ response }),
        (error: unknown) => ({ error }),
      );
    owned.submitted = true;
    let clickError: unknown;
    try {
      await page.getByRole(...VmCreatePage.create).click();
    } catch (error) {
      clickError = error;
    }
    const outcome = await responsePromise;
    if ('error' in outcome) {
      throw clickError instanceof Error
        ? clickError
        : new Error('VM Create response was not observed.');
    }
    const { response } = outcome;
    if (!response.ok()) {
      throw new Error(`VM Create returned HTTP ${response.status()}.`);
    }
    const result = (await response.json()) as { object?: ComputeRecord };
    if (!result.object?.id) {
      throw new Error('The successful VM Create response did not contain an ID.');
    }
    const vmId = result.object.id;
    owned.vmId = vmId;
    await recordVm(owned, 'created');
    owned.tenant = result.object.metadata?.tenant;
    const request = response.request().postDataJSON() as {
      object?: { metadata?: { name?: string; project?: string } };
    };
    const requestedMetadata = request.object?.metadata;
    if (requestedMetadata?.name === vmName) {
      owned.project = requestedMetadata.project ?? '';
    }
    await recordVm(owned, 'created');
    if (
      result.object.metadata?.name !== vmName ||
      !owned.tenant ||
      (config.tenant && owned.tenant !== config.tenant) ||
      owned.project === undefined ||
      (result.object.metadata?.project ?? '') !== owned.project
    ) {
      throw new Error('Create response ownership metadata is incomplete or does not match.');
    }
    if (clickError) {
      throw clickError instanceof Error ? clickError : new Error('VM Create click failed.');
    }
    await expectVmDetailsPage(page, vmName);
    await waitForVmToBeRunning(page, vmName, vmStartupTimeout);

    // Oracle for TC-UI-01: wait until the public API reports all disks as
    // registered volumes, then read each Volume through the same tenant API.
    // What the UI shows must match these records exactly.
    await expect
      .poll(async () => (await readVm(page, vmId)).status?.volumes?.length ?? 0, {
        timeout: 180_000,
        intervals: [1_000, 2_000, 5_000],
      })
      .toBe(additionalDisks + 1);
    const vm = await readVm(page, vmId);
    const entries = vm.status?.volumes ?? [];
    expect(entries.map((entry) => entry.diskKey).sort()).toEqual([
      'boot',
      ...Array.from({ length: additionalDisks }, (_, index) => `disk-${index + 1}`),
    ]);
    expect(new Set(entries.map((entry) => entry.volumeId)).size).toBe(additionalDisks + 1);
    const volumes = await Promise.all(
      entries.map(async (entry) => {
        if (!entry.volumeId) {
          throw new Error('The registered disk has no Volume ID.');
        }
        const result = await connectPost<{ object?: VolumeRecord }>(page, `${volumeApi}/Get`, {
          id: entry.volumeId,
        });
        if (result.object?.id !== entry.volumeId || !result.object.spec) {
          throw new Error('The tenant public API did not return the registered Volume.');
        }
        const { sizeGib, storageTier } = result.object.spec;
        if (!sizeGib || !storageTier) {
          throw new Error('The registered Volume is missing its size or storage tier.');
        }
        expect(sizeGib).toBe(entry.diskKey === 'boot' ? bootDiskGib : additionalDiskGib);
        expect(storageTier).toBe(config.tier);
        return { entry, volume: result.object, sizeGib, storageTier };
      }),
    );

    // The Storage section under test: heading count, one row per registered
    // volume with name, size, tier and boot indicator, no Actions column and
    // no add/edit/copy controls (TC-UI-02 read-only), and pager behavior for
    // TC-UI-04 — five rows per page, so six disks paginate and five do not.
    const checkStorage = async () => {
      await expect(
        page.getByRole('heading', { name: `Storage (${additionalDisks + 1})` }),
      ).toBeVisible();
      const table = page.getByRole('grid', { name: 'Virtual machine volumes' });
      const checkRows = async (pageVolumes: typeof volumes) => {
        await expect(table.getByRole('row')).toHaveCount(pageVolumes.length + 1);
        for (const { entry, volume, sizeGib, storageTier } of pageVolumes) {
          const row = table.getByRole('row').filter({
            has: page.getByText(volume.metadata?.name || entry.volumeId || '', { exact: true }),
          });
          await expect(row).toHaveCount(1);
          await expect(row.getByText(`${sizeGib} GiB`, { exact: true })).toBeVisible();
          await expect(row.getByText(storageTier, { exact: true })).toBeVisible();
          await expect(row.getByText('Boot disk', { exact: true })).toHaveCount(
            entry.diskKey === 'boot' ? 1 : 0,
          );
        }
      };
      const names = volumes.map(({ entry, volume }) => volume.metadata?.name || entry.volumeId);
      expect(new Set(names).size).toBe(volumes.length);
      await checkRows(volumes.slice(0, 5));
      await expect(table.getByRole('columnheader', { name: 'Actions' })).toHaveCount(0);
      const section = page
        .getByRole('heading', { name: `Storage (${additionalDisks + 1})` })
        .locator('..')
        .locator('..');
      await expect(section.getByRole('button', { name: /^(add|edit|copy)\b/i })).toHaveCount(0);
      const pagination = section.locator('.osac-vm-detail-table-pagination');
      if (volumes.length > 5) {
        await expect(pagination).toBeVisible();
        await pagination.getByRole('button', { name: 'Go to next page' }).click();
        await checkRows(volumes.slice(5));
        await pagination.getByRole('button', { name: 'Go to previous page' }).click();
        await checkRows(volumes.slice(0, 5));
      } else {
        await expect(pagination).toHaveCount(0);
      }
      await expect(page.getByRole('grid', { name: 'Virtual machine conditions' })).toBeVisible();
    };
    await checkStorage();
    // The same assertions must hold after a full page reload, proving the
    // table is served state, not a leftover from the create flow.
    await page.reload();
    await checkStorage();
    // TC-UI-02: the help dialog explains why the section is read-only.
    await page.getByRole('button', { name: 'Storage help' }).click();
    const help = page.getByRole('dialog', { name: 'Storage', exact: true });
    await expect(help).toContainText('Disks come from virtual machine create');
    await expect(help).toContainText('You cannot add disks on this page after create');
    await expect(help).toContainText('Attached disks are deleted with the virtual machine');
    return {
      vmName,
      vmId,
      tenant: owned.tenant,
      volumeIds: entries.map(({ volumeId }) => volumeId ?? ''),
      volumeNames: volumes.map(
        ({ entry, volume }) => volume.metadata?.name || entry.volumeId || '',
      ),
    };
  }
};

// TC-UI-01, TC-UI-02: a one-disk VM's Storage table must match its public API
// records (and survive a reload), the section must be read-only, and the help
// dialog must explain the disk lifecycle.
test('TC-UI-01, TC-UI-02 Show registered VM disks and read-only storage help', async ({
  page,
  browser,
}) => {
  test.setTimeout(lifecycleTimeout * 2);
  const config = await prepareConfig(browser, page, configured());
  await checkRegisteredStorage(page, 1, config);
});

// TC-UI-04: the same journey with five additional disks. The sixth row pushes
// the table past its five-row page size, so the pager must appear and step
// through every disk exactly once.
test('TC-UI-04 Paginate six registered VM disks', async ({ page, browser }) => {
  test.setTimeout(lifecycleTimeout * 2);
  const config = await prepareConfig(browser, page, configured());
  const registered = await checkRegisteredStorage(page, 5, config);
  // Cross-check the delete-confirmation disk count with a different number of
  // registered disks (TC-UI-06 verifies the full dialog journey with two):
  // the count must follow status.volumes, so six disks warn about six.
  await testStep('vm-storage', 'Close the Storage help popover', async () => {
    const help = page.getByRole('dialog', { name: 'Storage', exact: true });
    await page.keyboard.press('Escape');
    await expect(help).toBeHidden();
  });
  await testStep('vm-storage', 'Cross-check the six-disk delete warning', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await expect(deleteDialog.getByText(...VmDetailsPage.deleteWarning)).toHaveText(
      'This also permanently deletes 6 attached disks. This action cannot be undone.',
    );
    await deleteDialog.getByRole('button', { name: 'Cancel', exact: true }).click();
    await expect(deleteDialog).toBeHidden();
  });
});

// TC-UI-05: provision two tenants, each with its own user, SSH key and VM.
// Then run the same isolation matrix once per direction: a tenant must not
// see the other tenant's VM or volumes anywhere — not in a list, not on a
// details page, not in a direct API call — while still reading its own.
test('TC-UI-05 Keep registered VM storage isolated between tenants', async ({ page, browser }) => {
  test.setTimeout(1_200_000);
  const baseURL = process.env.OSAC_UI_BASE_URL;
  if (!baseURL) {
    throw new Error('The UI base URL is required for the second browser context.');
  }

  // First tenant on the default page, second tenant in an isolated browser
  // context so both sessions stay logged in at the same time.
  const firstConfig = await prepareConfig(browser, page, configured());
  secondContext = await browser.newContext({
    baseURL,
    ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
  });
  const secondPage = await secondContext.newPage();
  const secondConfig = await prepareConfig(browser, secondPage, configured());
  if (firstConfig.username === secondConfig.username) {
    throw new Error('Isolation requires two distinct tenant-user identities.');
  }
  const first = await checkRegisteredStorage(page, 1, firstConfig);
  const second = await checkRegisteredStorage(secondPage, 1, secondConfig);
  if (first.tenant === second.tenant || first.vmId === second.vmId) {
    throw new Error('Isolation requires resources in two distinct tenants.');
  }

  // One direction of the isolation matrix: `viewer` is the session of `own`'s
  // tenant and must be denied everything belonging to `foreign`, while its
  // own storage keeps working.
  const checkIsolation = async (
    viewer: Page,
    own: typeof first,
    foreign: typeof first,
  ): Promise<void> => {
    // Passive layer: record the body of every successful VM/Volume response
    // the page receives. None may mention any foreign identifier, and a body
    // that cannot be read counts as a leak rather than a pass.
    const forbidden = [foreign.vmId, foreign.vmName, ...foreign.volumeIds];
    const captured: Promise<boolean>[] = [];
    const captureResponse = (response: Response) => {
      const pathname = new URL(response.url()).pathname;
      if (
        response.ok() &&
        [
          `${computeApi}/Get`,
          `${computeApi}/List`,
          `${volumeApi}/Get`,
          `${volumeApi}/List`,
        ].includes(pathname)
      ) {
        captured.push(
          response.text().then(
            (body) => forbidden.some((identifier) => body.includes(identifier)),
            () => true,
          ),
        );
      }
    };
    viewer.on('response', captureResponse);
    try {
      // The VM list, filtered by the foreign VM's name, must stay empty.
      await openVmsPage(viewer);
      await viewer
        .getByRole('textbox', { name: 'Filter virtual machines by name' })
        .fill(foreign.vmName);
      await expect(
        viewer.getByRole('heading', { name: 'No virtual machines match your filters' }),
      ).toBeVisible();
      // Opening the foreign VM details by its ID must be denied by the API
      // with a Connect error whose complete body carries no foreign data, and
      // the page must render neither the foreign name nor a volumes table.
      const vmResponse = viewer.waitForResponse(
        (response) => {
          if (
            new URL(response.url()).pathname !== `${computeApi}/Get` ||
            response.request().method() !== 'POST'
          ) {
            return false;
          }
          const requestBody = response.request().postDataJSON() as { id?: string } | null;
          return requestBody?.id === foreign.vmId;
        },
        { timeout: 30_000 },
      );
      await viewer.goto(`/vms/${encodeURIComponent(foreign.vmId)}`);
      const deniedVm = await vmResponse;
      assertStorageAccessDenied(deniedVm.status(), await deniedVm.text(), foreign.vmId, forbidden);
      await expect(viewer.getByRole('heading', { name: foreign.vmName })).toHaveCount(0);
      await expect(viewer.getByRole('grid', { name: 'Virtual machine volumes' })).toHaveCount(0);

      // Direct Volume Get for the foreign boot volume must be denied the same
      // way — requested through the page's session so cookies and origin
      // match a real client.
      const volumeDenial = await viewer.evaluate(
        async ({ path, id }) => {
          const controller = new AbortController();
          const timer = setTimeout(() => controller.abort(), 30_000);
          try {
            const response = await fetch(path, {
              method: 'POST',
              headers: { 'Content-Type': 'application/json', 'Connect-Protocol-Version': '1' },
              body: JSON.stringify({ id }),
              signal: controller.signal,
            });
            return { status: response.status, body: await response.text() };
          } finally {
            clearTimeout(timer);
          }
        },
        { path: `${volumeApi}/Get`, id: foreign.volumeIds[0] },
      );
      assertStorageAccessDenied(
        volumeDenial.status,
        volumeDenial.body,
        foreign.volumeIds[0],
        forbidden,
      );
      // Positive control: the same tenant must still read its own Volume and
      // see its own VM details page with its volumes table.
      const ownVolume = await connectPost<{ object?: VolumeRecord }>(viewer, `${volumeApi}/Get`, {
        id: own.volumeIds[0],
      });
      if (ownVolume.object?.id !== own.volumeIds[0]) {
        throw new Error('The tenant could not read its own Volume.');
      }
      await viewer.goto(`/vms/${encodeURIComponent(own.vmId)}`);
      await expectVmDetailsPage(viewer, own.vmName);
      await expect(viewer.getByRole('grid', { name: 'Virtual machine volumes' })).toBeVisible();
    } finally {
      // Stop capturing before awaiting the recorded bodies: every promise in
      // `captured` must resolve before the listener is removed.
      viewer.off('response', captureResponse);
    }
    if ((await Promise.all(captured)).some(Boolean)) {
      throw new Error('A tenant response could not be inspected or exposed another tenant’s data.');
    }
  };

  // Both directions: B looking at A, then A looking at B.
  await test.step('tenant B cannot access tenant A storage', () =>
    checkIsolation(secondPage, second, first));
  await test.step('tenant A cannot access tenant B storage', () =>
    checkIsolation(page, first, second));
});

// TC-UI-06: on a run-owned VM with two registered disks, the delete
// confirmation states the permanent-deletion disk count, cancel leaves the VM
// and its storage visible, and confirm removes the VM from the tenant's list.
// The warning lists the count only, never individual disks. The
// zero-registered-volume variant is Not run: a safe fixture that can hold a VM
// without volumes arrives with the OSAC-9440 registration-pause fixture.
test('TC-UI-06 Warn before deleting attached disks', async ({ page, browser }) => {
  test.setTimeout(lifecycleTimeout * 2);
  const flow = 'vm-storage';
  const config = await prepareConfig(browser, page, configured());
  const registered = await testStep(flow, 'Prepare a VM with two registered disks', async () => {
    const result = await checkRegisteredStorage(page, 1, config);
    if (result.volumeIds.length !== 2) {
      throw new Error('TC-UI-06 requires exactly two registered disks.');
    }
    // The storage check leaves the Storage help popover open.
    const help = page.getByRole('dialog', { name: 'Storage', exact: true });
    await page.keyboard.press('Escape');
    await expect(help).toBeHidden();
    return result;
  });

  await testStep(flow, 'Open the delete confirmation', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await expect(deleteDialog.locator(...VmDetailsPage.deleteTitle)).toContainText(
      `Delete ${registered.vmName}?`,
    );
  });

  await testStep(flow, 'Verify the warning counts the attached disks', async () => {
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    const warning = deleteDialog.getByText(...VmDetailsPage.deleteWarning);
    await expect(warning).toHaveText(
      'This also permanently deletes 2 attached disks. This action cannot be undone.',
    );
    for (const name of registered.volumeNames) {
      await expect(deleteDialog.getByText(name, { exact: true })).toHaveCount(0);
    }
  });

  await testStep(flow, 'Cancel and verify the VM and its storage remain', async () => {
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await deleteDialog.getByRole('button', { name: 'Cancel', exact: true }).click();
    await expect(deleteDialog).toBeHidden();
    await expectVmDetailsPage(page, registered.vmName);
    await expect(page.getByRole('heading', { name: 'Storage (2)' })).toBeVisible();
    await expect(page.getByRole('grid', { name: 'Virtual machine volumes' })).toBeVisible();
  });

  await testStep(flow, 'Confirm the delete and verify the VM leaves the list', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    await confirmVmDeletion(page, registered.vmName);
    await waitForVmToBeDeleted(page, registered.vmName);
    // The UI list no longer shows the VM; also verify through the tenant
    // public API that the ComputeInstance is confirmed absent before
    // recording the scenario's deletion as complete.
    await expect
      .poll(
        async () => ((await findVm(page, registered.vmId)) === undefined ? 'absent' : 'present'),
        {
          timeout: 180_000,
          intervals: [1_000, 2_000, 5_000],
        },
      )
      .toBe('absent');
  });

  await testStep(flow, 'Record the completed deletion', async () => {
    const record = ownership.find((candidate) => candidate.vmId === registered.vmId);
    if (!record) {
      throw new Error('The deleted VM has no ownership journal record.');
    }
    // The scenario completed this deletion; afterEach must not retry it.
    await recordVm(record, 'deleted');
  });
});
