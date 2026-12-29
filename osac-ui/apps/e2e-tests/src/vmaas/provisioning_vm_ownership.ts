import { type Page } from '@playwright/test';

import {
  expectComputeInstanceDeleted,
  findComputeInstanceIdByName,
} from '../../../../libs/osac-cli/src/compute_instance';
import { logProgress } from '../../../../libs/test-utils/src/general/test_progress';
import {
  deleteVmUnlessDeleting,
  expectVmDetailsPage,
} from '../../../../libs/test-utils/src/vms.page';
import { createJsonRunStateStore } from '../shared/json_run_state';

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
}

export type ProvisioningVmCleanupOutcome =
  | 'deleted'
  | 'absent'
  | 'unrecorded'
  | 'foreign'
  | 'unverified';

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

const store = createJsonRunStateStore<ProvisioningVmOwnership | undefined>(
  'osac-provisioning-vm-ownership',
  { pathEnv: 'OSAC_PROVISIONING_VM_OWNERSHIP_FILE' },
);

/** Record the compute instance this run created. */
export const writeProvisioningVmOwnership = (ownership: ProvisioningVmOwnership): void => {
  store.write(ownership);
};

/** Read the recorded instance, or undefined when this run created none. */
export const readProvisioningVmOwnership = (): ProvisioningVmOwnership | undefined => {
  const value = store.read(undefined);
  if (value !== undefined && !isOwnership(value)) {
    throw new Error('Invalid provisioning VM ownership state.');
  }
  return value;
};

export const removeProvisioningVmOwnership = (): void => {
  store.remove();
};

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
    removeProvisioningVmOwnership();
    return 'absent';
  }
  if (listedId !== vmId) {
    logProgress(
      flow,
      `Leaving VM "${vmName}" alone: the tenant holds instance ${listedId}, but this run created ${vmId}.`,
    );
    removeProvisioningVmOwnership();
    return 'foreign';
  }

  // Discover this exact instance by ID; a name lookup or list page could resolve
  // to a different run's VM or miss one beyond the first page. deleteVmIfPresent
  // itself skips the delete action while the instance reports Deleting.
  await page.goto(`/vms/${encodeURIComponent(vmId)}`, { waitUntil: 'domcontentloaded' });
  if (!(await detailsPageShowsVm(page, ownership))) {
    logProgress(flow, `Could not open instance ${vmId} by ID; keeping the record for a retry.`);
    return 'unverified';
  }

  // Skips the delete action when the instance already reports Deleting, and
  // does not wait on the tenant list: a transient list error must not fail
  // cleanup before the API confirms the deletion.
  await deleteVmUnlessDeleting(page, vmName);
  await expectComputeInstanceDeleted(tenantName, vmName);
  removeProvisioningVmOwnership();
  return 'deleted';
};
