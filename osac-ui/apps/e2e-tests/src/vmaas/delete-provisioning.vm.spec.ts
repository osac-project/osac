import { test } from '@playwright/test';

import { createVmFromCatalog } from './create_vm_flow';
import {
  removeProvisioningVmOwnership,
  writeProvisioningVmOwnership,
} from './provisioning_vm_ownership';
import {
  expectComputeInstanceDeleted,
  expectComputeInstanceState,
} from '../../../../libs/osac-cli/src/compute_instance';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  confirmVmDeletion,
  deleteVmIfPresent,
  openVmDeleteDialog,
  waitForVmDetailsStatus,
  waitForVmToBeDeleted,
} from '../../../../libs/test-utils/src/vms.page';
import { provisioningVmTestName, tenantNameOrSkip } from '../shared/test_data';

const flow = 'vm-delete-provisioning';
const vmName = provisioningVmTestName;

test(`deletes VM ${vmName} while it is still provisioning`, async ({ page }) => {
  // Creating the VM, confirming it is still provisioning, and waiting for the
  // delete to finish. The creation timeout inside the flow dominates.
  test.setTimeout(600_000);
  const tenantName = tenantNameOrSkip();
  if (!tenantName) {
    logProgress(flow, 'Skipped: tenant_name is not configured.');
    return;
  }

  let deletionCompleted = false;
  try {
    await testStep(
      'vm-delete-provisioning',
      `Create VM "${vmName}" without waiting for Running`,
      () =>
        createVmFromCatalog(page, {
          progressLabel: flow,
          vmName,
          waitForRunning: false,
          // Recorded as soon as the details page appears, so a later failure or
          // timeout still leaves the teardown a precise instance to clean up.
          onVmCreated: (vmId) =>
            writeProvisioningVmOwnership({
              tenantName,
              vmName,
              vmId,
              createdAt: new Date().toISOString(),
            }),
        }),
    );

    // The compute instance reports Starting for the whole provisioning window,
    // so the details page shows the VM as provisioning right after creation.
    await testStep(flow, `Verify VM "${vmName}" is still provisioning`, () =>
      waitForVmDetailsStatus(page, vmName, 'Starting', 60_000),
    );

    await testStep(flow, `Open the delete dialog for VM "${vmName}"`, () =>
      openVmDeleteDialog(page, vmName),
    );

    // The details page does not refresh on its own, so read the state through
    // the CLI with the dialog already open. This is the freshest observation
    // available immediately before the delete request is sent.
    await testStep(flow, `Verify the CLI still reports VM "${vmName}" as starting`, () =>
      expectComputeInstanceState(tenantName, vmName, 'STARTING', 30_000),
    );

    await testStep(flow, `Confirm the delete for VM "${vmName}" while it is provisioning`, () =>
      confirmVmDeletion(page, vmName),
    );

    await testStep(flow, `Verify VM "${vmName}" is deleted`, () =>
      // Deleting a provisioning VM also stops the provisioning job, so allow
      // more time than the default before the row disappears.
      waitForVmToBeDeleted(page, vmName, 300_000),
    );
    await testStep(flow, `Verify VM "${vmName}" is deleted through the API`, () =>
      expectComputeInstanceDeleted(tenantName, vmName),
    );
    deletionCompleted = true;
    await removeProvisioningVmOwnership();
  } finally {
    if (!deletionCompleted) {
      // Reached when anything up to and including the deletion checks fails, so
      // a confirmed request with a stuck delete is retried rather than skipped.
      // The project teardown covers a test that times out before reaching here.
      try {
        await testStep(flow, `Delete leftover VM "${vmName}"`, () =>
          deleteVmIfPresent(page, vmName),
        );
        await removeProvisioningVmOwnership();
      } catch (error) {
        logProgress(
          flow,
          `Cleanup of VM "${vmName}" failed: ${error instanceof Error ? error.message : String(error)}`,
        );
      }
    }
  }
});
