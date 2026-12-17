import { type Page } from '@playwright/test';
import { readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import {
  expectComputeInstanceAbsentByName,
  findComputeInstanceIdByName,
} from '../../../../libs/osac-cli/src/compute_instance';
import { logProgress } from '../../../../libs/test-utils/src/general/test_progress';
import {
  deleteVmIfPresent,
  expectVmDetailsPage,
  isVmDeleting,
} from '../../../../libs/test-utils/src/vms.page';

/**
 * Identity of the VM a run created, so cleanup only removes that instance.
 *
 * The compute instance ID is a per-resource identifier, while the VM and tenant
 * names are reused by every run at the same instance index. Recording the ID
 * therefore separates this run's VM from an instance another run left behind.
 */
export interface ProvisioningVmOwnership {
  tenantName: string;
  vmName: string;
  vmId: string;
  /** ISO timestamp of the create request that produced the instance. */
  createdAt: string;
}

export type ProvisioningVmCleanupOutcome =
  | 'deleted'
  | 'absent'
  | 'unrecorded'
  | 'foreign'
  | 'unverified';

const testInstance = process.env.OSAC_E2E_INSTANCE ?? '1';
if (!/^[0-9]+$/.test(testInstance)) {
  throw new Error('OSAC_E2E_INSTANCE must be a non-negative integer.');
}

/**
 * Resolved per call so a test can point every read, write and removal at its own
 * store. Without the override the helper tests would rewrite and delete the
 * record a real run keeps for its teardown.
 */
const ownershipFile = (): string =>
  process.env.OSAC_PROVISIONING_VM_OWNERSHIP_FILE ??
  path.join(tmpdir(), `osac-provisioning-vm-ownership-${testInstance}.json`);

const isOwnership = (value: unknown): value is ProvisioningVmOwnership => {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return false;
  }
  const record = value as Record<string, unknown>;
  return (
    typeof record.tenantName === 'string' &&
    record.tenantName.length > 0 &&
    typeof record.vmName === 'string' &&
    record.vmName.length > 0 &&
    typeof record.vmId === 'string' &&
    record.vmId.length > 0
  );
};

/** Record the compute instance this run created. */
export const writeProvisioningVmOwnership = async (
  ownership: ProvisioningVmOwnership,
): Promise<void> => {
  await writeFile(ownershipFile(), `${JSON.stringify(ownership)}\n`, {
    encoding: 'utf8',
    mode: 0o600,
  });
};

/** Read the recorded instance, or undefined when this run created none. */
export const readProvisioningVmOwnership = async (): Promise<
  ProvisioningVmOwnership | undefined
> => {
  try {
    const value: unknown = JSON.parse(await readFile(ownershipFile(), 'utf8'));
    if (!isOwnership(value)) {
      throw new Error(`Invalid provisioning VM ownership state in ${ownershipFile()}.`);
    }
    return value;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') {
      return undefined;
    }
    throw error;
  }
};

export const removeProvisioningVmOwnership = (): Promise<void> =>
  rm(ownershipFile(), { force: true });

/** Report whether the instance the tenant holds is the one this run created. */
export const isOwnedProvisioningVm = (
  ownership: ProvisioningVmOwnership,
  found: { id: string },
): boolean => ownership.vmId === found.id;

const detailsPageShowsVm = async (
  page: Page,
  ownership: ProvisioningVmOwnership,
): Promise<boolean> => {
  try {
    await expectVmDetailsPage(page, ownership.vmName, 10_000);
    return true;
  } catch {
    return false;
  }
};

/**
 * Delete the VM this run recorded, and only that VM.
 *
 * Teardown runs even when a prerequisite failed and the spec never started, so
 * a same-named instance from another run must be left alone. The tenant VM list
 * shows one page only, so presence is decided through the API and the instance
 * is opened by its own ID rather than by name.
 */
export const deleteRecordedProvisioningVm = async (
  page: Page,
  ownership: ProvisioningVmOwnership | undefined,
  flow: string,
): Promise<ProvisioningVmCleanupOutcome> => {
  if (!ownership) {
    logProgress(flow, 'No compute instance was recorded for this run.');
    return 'unrecorded';
  }

  const { tenantName, vmName, vmId } = ownership;
  const listedId = await findComputeInstanceIdByName(tenantName, vmName);
  if (listedId === undefined) {
    logProgress(flow, `VM "${vmName}" is already absent.`);
    await removeProvisioningVmOwnership();
    return 'absent';
  }
  if (!isOwnedProvisioningVm(ownership, { id: listedId })) {
    logProgress(
      flow,
      `Leaving VM "${vmName}" alone: the tenant holds instance ${listedId}, but this run created ${vmId}.`,
    );
    await removeProvisioningVmOwnership();
    return 'foreign';
  }

  // Discover this exact instance by ID; a name lookup or list page could resolve
  // to a different run's VM or miss one beyond the first page.
  await page.goto(`/vms/${encodeURIComponent(vmId)}`, { waitUntil: 'domcontentloaded' });
  if (!(await detailsPageShowsVm(page, ownership))) {
    logProgress(flow, `Could not open instance ${vmId} by ID; keeping the record for a retry.`);
    return 'unverified';
  }

  if (!(await isVmDeleting(page))) {
    await deleteVmIfPresent(page, vmName);
  }
  // The deletion is asynchronous, so confirm through the API before dropping the
  // record; the UI list is paginated and cannot prove absence on its own.
  await expectComputeInstanceAbsentByName(tenantName, vmName);
  await removeProvisioningVmOwnership();
  return 'deleted';
};
