import { type Page } from '@playwright/test';
import { readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import { logProgress } from '../../../../libs/test-utils/src/general/test_progress';
import {
  deleteVmIfPresent,
  expectVmDetailsPage,
  getVmDetailsId,
  listVmNames,
  openVmDetailsPage,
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

export type ProvisioningVmCleanupOutcome = 'deleted' | 'absent' | 'unrecorded' | 'foreign';

const testInstance = process.env.OSAC_E2E_INSTANCE ?? '1';
if (!/^[0-9]+$/.test(testInstance)) {
  throw new Error('OSAC_E2E_INSTANCE must be a non-negative integer.');
}

const ownershipFile = path.join(tmpdir(), `osac-provisioning-vm-ownership-${testInstance}.json`);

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
  await writeFile(ownershipFile, `${JSON.stringify(ownership)}\n`, {
    encoding: 'utf8',
    mode: 0o600,
  });
};

/** Read the recorded instance, or undefined when this run created none. */
export const readProvisioningVmOwnership = async (): Promise<
  ProvisioningVmOwnership | undefined
> => {
  try {
    const value: unknown = JSON.parse(await readFile(ownershipFile, 'utf8'));
    if (!isOwnership(value)) {
      throw new Error(`Invalid provisioning VM ownership state in ${ownershipFile}.`);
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
  rm(ownershipFile, { force: true });

/** Report whether the instance the tenant holds is the one this run created. */
export const isOwnedProvisioningVm = (
  ownership: ProvisioningVmOwnership,
  found: { id: string },
): boolean => ownership.vmId === found.id;

/**
 * Delete the VM this run recorded, and only that VM.
 *
 * Teardown runs even when a prerequisite failed and the spec never started, so
 * a same-named instance from another run must be left alone. The absence check
 * still cleans up an instance created by an attempt that timed out later.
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

  // Clear URL filters and the persisted project selection before discovery.
  await page.goto('/vms?project=', { waitUntil: 'domcontentloaded' });
  const names = await listVmNames(page);
  if (!names.includes(ownership.vmName)) {
    logProgress(flow, `VM "${ownership.vmName}" is already absent.`);
    await removeProvisioningVmOwnership();
    return 'absent';
  }

  await openVmDetailsPage(page, ownership.vmName);
  await expectVmDetailsPage(page, ownership.vmName);
  const foundId = getVmDetailsId(page);
  if (!isOwnedProvisioningVm(ownership, { id: foundId })) {
    logProgress(
      flow,
      `Leaving VM "${ownership.vmName}" alone: the tenant holds instance ${foundId}, but this run created ${ownership.vmId}.`,
    );
    await removeProvisioningVmOwnership();
    return 'foreign';
  }

  await deleteVmIfPresent(page, ownership.vmName);
  await removeProvisioningVmOwnership();
  return 'deleted';
};
