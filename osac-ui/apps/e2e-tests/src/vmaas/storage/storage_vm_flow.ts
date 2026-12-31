/**
 * The VM create wizard and the registered-volume oracle.
 *
 * createRegisteredStorageVm launches one run-owned VM from the run's catalog
 * item, waits until every disk is registered as a Volume, and returns the
 * facts the Storage-section checks compare against. Every phase is a
 * reported step, so a failure names the phase that broke, and the ownership
 * journal is written before the create click so cleanup never has to guess
 * what may exist.
 *
 * Consumed by storage.vm.spec.ts and storage_isolation.ts (through
 * RegisteredStorage); the wizard needs a deployed UI, so it has no hermetic
 * helper spec.
 */

import { type Page, type Response, expect } from '@playwright/test';
import { randomUUID } from 'node:crypto';

import { type StorageUserConfig } from './storage_env';
import { selectLinuxGuestOs } from './storage_ui';
import {
  type ComputeRecord,
  type VmOwnership,
  type VolumeRecord,
  createPath,
  createVmOwnership,
  readVm,
  readVolume,
  recordVm,
} from './storage_vm_ownership';
import { VmCreatePage } from '../../../../../libs/locators/vms';
import {
  launchCatalogItem,
  openCatalogItemDetails,
} from '../../../../../libs/test-utils/src/catalog.page';
import { selectOption } from '../../../../../libs/test-utils/src/general/form_controls';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';
import { openCatalogPage } from '../../../../../libs/test-utils/src/main.page';
import {
  expectVmDetailsPage,
  waitForVmToBeRunning,
} from '../../../../../libs/test-utils/src/vms.page';

/**
 * The session a storage test acts as: the tenant user's configuration plus
 * what the tenant fixture adds at setup (its throwaway SSH key, the tenant it
 * created, and whether the browser session is already logged in).
 */
export interface StorageVmConfig extends StorageUserConfig {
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

/**
 * A unique VM name per run: names are reused across runs while IDs are not,
 * so the random suffix keeps a leftover VM from ever colliding with one.
 * Exported so the hold journey can arm for the exact name before creation.
 */
export const storageVmName = (): string =>
  `storage-e2e-${randomUUID().replace(/-/g, '').slice(0, 16)}`;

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
    launchStorageVm(page, vmName, additionalDisks, config, owned, progressLabel),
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

/**
 * Create one VM through the wizard: open it, fill every step, and submit with
 * the ownership journal recording what the server committed. Each phase is
 * its own reported step, so the report narrates open, fill and submit like
 * the manual test case.
 */
const launchStorageVm = async (
  page: Page,
  vmName: string,
  additionalDisks: number,
  config: StorageVmConfig,
  owned: VmOwnership,
  progressLabel: string,
): Promise<void> => {
  await testStep(progressLabel, 'Open the create wizard for the run-owned catalog item', () =>
    openCreateWizard(page, config),
  );
  await testStep(progressLabel, 'Fill the wizard steps for the run-owned VM', () =>
    fillCreateWizard(page, vmName, additionalDisks, config),
  );
  await testStep(progressLabel, 'Submit the wizard and record the VM identity', () =>
    submitCreate(page, vmName, config, owned),
  );
};

/** Log in as the tenant user if needed and start the run's catalog item. */
const openCreateWizard = async (page: Page, config: StorageVmConfig): Promise<void> => {
  // Log in as the fixture's tenant user unless a previous test in this file
  // already established the session on this page.
  if (!config.sessionReady) {
    await openAndLogin(page, '/', config.username, config.password, 'tenant_user');
  }
  // The catalog item is run-owned, so it is safe to resolve by name.
  await openCatalogPage(page);
  await openCatalogItemDetails(page, config.catalog);
  await launchCatalogItem(page, config.catalog);
};

/**
 * Select the wizard's SSH key: the fixture's throwaway key when it registered
 * one, otherwise any secret except the placeholder. The pattern fallback
 * keeps a fixture-less local run working instead of selecting "No secret
 * available".
 */
const selectSshKey = async (page: Page, config: StorageVmConfig): Promise<void> => {
  await selectOption(
    page,
    VmCreatePage.sshPublicKey,
    config.sshKey ?? /^(?!No secret available$).+$/,
    0,
    Boolean(config.sshKey),
  );
};

/** Fill every wizard step up to, but not including, the Create click. */
const fillCreateWizard = async (
  page: Page,
  vmName: string,
  additionalDisks: number,
  config: StorageVmConfig,
): Promise<void> => {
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

  // Step 6: SSH key — the fixture's throwaway key when present, any other
  // secret otherwise.
  await selectSshKey(page, config);
  await page.getByRole(...VmCreatePage.next).click();
};

/**
 * Submit the wizard and record the server's identity for the new VM. The
 * journal is written before the click, and the create response is captured as
 * a pair with that click: a lost response can never be reported as success,
 * and a click that fails after the request went out can never be reported as
 * "never submitted".
 */
const submitCreate = async (
  page: Page,
  vmName: string,
  config: StorageVmConfig,
  owned: VmOwnership,
): Promise<void> => {
  // The journal is written before the create click: even a total crash from
  // here on leaves a record naming this VM, so cleanup never has to guess.
  await recordVm(owned, 'create-pending', true);

  // Arm the response listener before the click so the two are captured as a
  // pair.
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
  await recordCreatedIdentity(response, vmName, config, owned);

  // The click itself may have failed after the request was sent (Playwright
  // retries can throw while the server commits). Surface that only after the
  // ownership was recorded, so cleanup still runs for the committed VM.
  if (clickError) {
    throw clickError instanceof Error ? clickError : new Error('VM Create click failed.');
  }
};

/**
 * Record the identity the server committed for the new VM, then cross-check
 * it against what this run asked for, so cleanup only ever trusts the server's
 * answer and refuses a VM that is not this run's.
 */
const recordCreatedIdentity = async (
  response: Response,
  vmName: string,
  config: StorageVmConfig,
  owned: VmOwnership,
): Promise<void> => {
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
  // The project is only trusted when the request names this run's VM.
  const request = response.request().postDataJSON() as {
    object?: { metadata?: { name?: string; project?: string } };
  };
  const requestedMetadata = request.object?.metadata;
  if (requestedMetadata?.name === vmName) {
    owned.project = requestedMetadata.project ?? '';
  }
  await recordVm(owned, 'created');
  // Cross-check the committed identity against the request: name, tenant
  // and project must all match what this run asked for, or the VM is not
  // this run's and cleanup must refuse it.
  if (
    result.object.metadata?.name !== vmName ||
    !owned.tenant ||
    (config.tenant && owned.tenant !== config.tenant) ||
    owned.project === undefined ||
    (result.object.metadata?.project ?? '') !== owned.project
  ) {
    throw new Error('Create response ownership metadata is incomplete or does not match.');
  }
};

/**
 * Launch a boot-only VM without waiting for registration. The hold journey
 * arms for the supplied name first, then binds the fixture to the recorded
 * public ID. The shared wizard still journals ownership before submission
 * and reports each phase; returned volume collections stay empty until the
 * caller releases the hold and invokes waitForRegisteredVolumes.
 */
export const launchBootOnlyStorageVm = async (
  page: Page,
  vmName: string,
  config: StorageVmConfig,
  progressLabel: string,
): Promise<RegisteredStorage> => {
  const owned = createVmOwnership(page, vmName, config.tenant);
  await testStep(progressLabel, `Launch VM "${vmName}" with its boot disk`, () =>
    launchStorageVm(page, vmName, 0, config, owned, progressLabel),
  );
  await expectVmDetailsPage(page, vmName);
  // Re-check the recorded identity locally: the type system cannot carry
  // submitCreate's guarantee across the reported step boundary.
  const vmId = owned.vmId;
  if (!vmId) {
    throw new Error('The launched VM has no recorded ID.');
  }
  return {
    vmName,
    vmId,
    tenant: owned.tenant ?? '',
    volumeIds: [],
    volumeNames: [],
    volumes: [],
    ownership: owned,
  };
};

/**
 * Wait until the public API reports every disk as a registered volume, then
 * read each Volume through the same tenant API. What the UI shows must match
 * these records exactly, so they are the oracle for the Storage section.
 * timeoutMs normally covers registration after Running; the hold journey
 * includes VM startup too because its fixture gates workload creation.
 */
export const waitForRegisteredVolumes = async (
  page: Page,
  vmId: string,
  additionalDisks: number,
  config: StorageVmConfig,
  timeoutMs = 180_000,
  onObservedVolumeIds?: (ids: string[]) => Promise<void>,
) => {
  // Volume registration lags the VM's Running state; poll until every disk
  // the wizard requested has a Volume ID behind it. Each poll read stashes
  // the IDs it saw, so the recorder below can journal them even when the
  // validating re-read fails right after the poll succeeds.
  let pollObservedVolumeIds: string[] = [];
  await expect
    .poll(
      async () => {
        const volumes = (await readVm(page, vmId)).status?.volumes ?? [];
        pollObservedVolumeIds = volumes.flatMap(({ volumeId }) => (volumeId ? [volumeId] : []));
        return volumes.length;
      },
      {
        timeout: timeoutMs,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toBe(additionalDisks + 1);
  // Journal what the poll observed before any further read can fail. The
  // recorder runs outside the poll, so a journal-write failure propagates
  // immediately instead of being retried as a polling failure.
  await onObservedVolumeIds?.(pollObservedVolumeIds);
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
      const volume = await readVolume(page, entry.volumeId);
      // readVolume guarantees the spec is present; the fallback only satisfies
      // the type checker, which cannot see across the helper boundary.
      const { sizeGib, storageTier } = volume.spec ?? {};
      if (!sizeGib || !storageTier) {
        throw new Error('The registered Volume is missing its size or storage tier.');
      }
      expect(sizeGib).toBe(entry.diskKey === 'boot' ? bootDiskGib : additionalDiskGib);
      expect(storageTier).toBe(config.tier);
      return { entry, volume, sizeGib, storageTier };
    }),
  );
  return volumes;
};
