import { type Page, expect } from '@playwright/test';

import { selectLinuxGuestOs } from './storage_ui';
import {
  type ComputeRecord,
  type VmOwnership,
  type VolumeRecord,
  createPath,
  createVmOwnership,
  readVm,
  recordVm,
  volumeApi,
} from './storage_vm_ownership';
import { VmCreatePage } from '../../../../../libs/locators/vms';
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
  expectVmDetailsPage,
  waitForVmToBeRunning,
} from '../../../../../libs/test-utils/src/vms.page';

export interface StorageVmConfig {
  username: string;
  password: string;
  catalog: string;
  project: string;
  instanceType: string;
  diskImage: string;
  tier: string;
  sshKey?: string;
  tenant?: string;
  sessionReady?: boolean;
}

/** Facts about a registered VM that later checks treat as tenant-private. */
export interface RegisteredStorage {
  vmName: string;
  vmId: string;
  tenant: string;
  volumeIds: string[];
  volumeNames: string[];
  volumes: {
    entry: { diskKey?: string; volumeId?: string };
    volume: VolumeRecord;
    sizeGib: string;
    storageTier: string;
  }[];
  ownership: VmOwnership;
}

const bootDiskGib = '20';
const additionalDiskGib = '5';
const vmStartupTimeout = 300_000;

const storageVmName = (): string => `storage-e2e-${randomUUIDForVm()}`;

const randomUUIDForVm = (): string =>
  Math.random().toString(36).slice(2, 10) + Math.random().toString(36).slice(2, 10);

/**
 * Launch one run-owned VM from the run's catalog item with `additionalDisks`
 * extra disks on the configured tier, wait until every disk is registered as
 * a Volume, and return the facts the Storage-section checks compare against.
 * Every phase is a reported step, so a failure names the phase that broke.
 */
export const createRegisteredStorageVm = async (
  page: Page,
  additionalDisks: number,
  config: StorageVmConfig,
  progressLabel: string,
): Promise<RegisteredStorage> => {
  const vmName = storageVmName();
  const owned = createVmOwnership(page, vmName, config.tenant);

  await testStep(progressLabel, `Launch VM "${vmName}" with ${additionalDisks + 1} disks`, () =>
    launchStorageVm(page, vmName, additionalDisks, config, owned),
  );

  await expectVmDetailsPage(page, vmName);
  await testStep(progressLabel, `Wait for VM "${vmName}" to reach Running`, () =>
    waitForVmToBeRunning(page, vmName, vmStartupTimeout),
  );

  // The launch step guarantees the ID exists (it throws otherwise), but the
  // type system cannot see across the step boundary — re-derive it locally so
  // the compiler enforces the same guarantee for the wait and the return.
  const vmId = owned.vmId;
  if (!vmId) {
    throw new Error('The launched VM has no recorded ID.');
  }
  const volumes = await testStep(
    progressLabel,
    `Wait for all ${additionalDisks + 1} disks to register as volumes`,
    () => waitForRegisteredVolumes(page, vmId, additionalDisks, config),
  );

  return {
    vmName,
    vmId,
    tenant: owned.tenant ?? '',
    volumeIds: volumes.map(({ entry }) => entry.volumeId ?? ''),
    volumeNames: volumes.map(({ volume, entry }) => volume.metadata?.name || entry.volumeId || ''),
    volumes,
    ownership: owned,
  };
};

/** Fill the create wizard and submit, capturing the create response as a pair
 * with its click so a lost response can never be reported as success and a
 * failed click after the request went out can never be reported as
 * "never submitted". The ownership journal is written first. */
const launchStorageVm = async (
  page: Page,
  vmName: string,
  additionalDisks: number,
  config: StorageVmConfig,
  owned: VmOwnership,
): Promise<void> => {
  // Log in as the fixture's tenant user unless a previous test in this file
  // already established the session on this page.
  if (!config.sessionReady) {
    await openAndLogin(page, '/', config.username, config.password, 'tenant_user');
  }
  // The catalog item is run-owned, so it is safe to resolve by name.
  await openCatalogPage(page);
  await openCatalogItemDetails(page, config.catalog);
  await launchCatalogItem(page, config.catalog);

  // Step 1: project and VM name. The project is preselected from the wizard
  // defaults; the name is unique per run so a leftover VM can never collide.
  await selectOption(page, VmCreatePage.project, config.project, 0, true);
  await page.locator(...VmCreatePage.vmName).fill(vmName);
  await page.getByRole(...VmCreatePage.next).click();

  // Step 2: disk image. Catalog items that pin the image render the selector
  // disabled; only then does the guest-OS card appear and need a choice.

  await expect(page.locator(...VmCreatePage.diskImage)).toBeVisible();
  if (await page.locator(...VmCreatePage.diskImage).isEnabled()) {
    await selectLinuxGuestOs(page);
    await selectOption(page, VmCreatePage.diskImage, config.diskImage, 0, true);
  }

  // Step 3: instance type. The run's type is preselected as the only option.
  await selectOption(page, VmCreatePage.instanceType, config.instanceType);
  await page.getByRole(...VmCreatePage.next).click();

  // Step 4: disks. Boot disk size is fixed so the volumes oracle below can
  // assert exact sizes; every additional disk lands on the run's tier.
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

  // Step 5: networking stays on the tenant default; the wizard preselects it
  // and the assertion proves nothing silently changed underneath.
  await expect(page.locator(...VmCreatePage.useTenantDefaultNetwork)).toBeChecked();
  await page.getByRole(...VmCreatePage.next).click();

  // Step 6: SSH key. Prefer the fixture's throwaway key; the pattern accepts
  // any other secret if the fixture could not register one.
  await selectOption(
    page,
    VmCreatePage.sshPublicKey,
    config.sshKey ?? /^(?!No secret available$).+$/,
    0,
    Boolean(config.sshKey),
  );
  await page.getByRole(...VmCreatePage.next).click();

  // The journal is written before the create click: even a total crash from
  // here on leaves a record naming this VM, so cleanup never has to guess.
  await recordVm(owned, 'create-pending', true);

  // Arm the response listener before the click so the two are captured as a
  // pair — a lost response can never be reported as success, and a click
  // that fails after the request went out can never be reported as
  // "never submitted".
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
  // From this point the create outcome is uncertain until the response lands.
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

  // Record the server's identity for this VM before anything else can fail.
  // The tenant and project are taken from the response, never from the
  // request, so cleanup trusts what the server actually committed.
  owned.vmId = result.object.id;
  await recordVm(owned, 'created');
  owned.tenant = result.object.metadata?.tenant;
  // Cross-check the committed identity against the request: name, tenant
  // and project must all match what this run asked for, or the VM is not
  // this run's and cleanup must refuse it.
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
  // The click itself may have failed after the request was sent (Playwright
  // retries can throw while the server commits). Surface that only after the
  // ownership was recorded, so cleanup still runs for the committed VM.
  if (clickError) {
    throw clickError instanceof Error ? clickError : new Error('VM Create click failed.');
  }
};

/**
 * Wait until the public API reports every disk as a registered volume, then
 * read each Volume through the same tenant API. What the UI shows must match
 * these records exactly, so they are the oracle for the Storage section.
 */
export const waitForRegisteredVolumes = async (
  page: Parameters<typeof readVm>[0],
  vmId: string,
  additionalDisks: number,
  config: StorageVmConfig,
) => {
  // Volume registration lags the VM's Running state; poll until every disk
  // the wizard requested has a Volume ID behind it.
  await expect
    .poll(async () => (await readVm(page, vmId)).status?.volumes?.length ?? 0, {
      timeout: 180_000,
      intervals: [1_000, 2_000, 5_000],
    })
    .toBe(additionalDisks + 1);
  const vm = await readVm(page, vmId);
  const entries = vm.status?.volumes ?? [];
  // The disk keys must be exactly boot + disk-1..disk-N, each with its own
  // Volume ID — a duplicate or missing key means registration is broken.
  expect(entries.map((entry) => entry.diskKey).sort()).toEqual([
    'boot',
    ...Array.from({ length: additionalDisks }, (_, index) => `disk-${index + 1}`),
  ]);
  expect(new Set(entries.map((entry) => entry.volumeId)).size).toBe(additionalDisks + 1);
  // Read every Volume through the same tenant session the UI uses. These
  // records are the oracle: whatever the Storage section shows must match
  // them exactly, including the sizes the wizard requested.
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
  return volumes;
};
