import { test } from '@playwright/test';

import { createVmFromCatalog } from './create_vm_flow';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  deleteVm,
  deleteVmIfPresent,
  waitForVmDetailsStatus,
  waitForVmToBeDeleted,
} from '../../../../libs/test-utils/src/vms.page';
import { provisioningVmTestName, tenantNameOrSkip } from '../shared/test_data';

const vmName = provisioningVmTestName;

test(`deletes VM ${vmName} while it is still provisioning`, async ({ page }) => {
  // Creating the VM, confirming it has not reached Running, and waiting for the
  // delete to finish. The creation timeout inside the flow dominates.
  test.setTimeout(600_000);
  const tenantName = tenantNameOrSkip();
  if (!tenantName) {
    logProgress('vm-delete-provisioning', 'Skipped: tenant_name is not configured.');
    return;
  }

  let deletionConfirmed = false;
  try {
    await testStep(
      'vm-delete-provisioning',
      `Create VM "${vmName}" without waiting for Running`,
      () =>
        createVmFromCatalog(page, {
          progressLabel: 'vm-delete-provisioning',
          vmName,
          waitForRunning: false,
        }),
    );

    // The compute instance reports Starting for the whole provisioning window,
    // so the details page still shows the VM as provisioning at this point.
    // Requesting the delete here is the edge case this test covers.
    await testStep('vm-delete-provisioning', `Verify VM "${vmName}" is still provisioning`, () =>
      waitForVmDetailsStatus(page, vmName, 'Starting', 60_000),
    );

    await testStep('vm-delete-provisioning', `Delete VM "${vmName}" while it is provisioning`, () =>
      deleteVm(page, vmName),
    );
    deletionConfirmed = true;

    await testStep('vm-delete-provisioning', `Verify VM "${vmName}" is deleted`, () =>
      // Deleting a provisioning VM also stops the provisioning job, so allow
      // more time than the default before the row disappears.
      waitForVmToBeDeleted(page, vmName, 300_000),
    );
  } finally {
    if (!deletionConfirmed) {
      // A failure before the delete was confirmed leaves the provisioning VM
      // behind; remove it so the next run starts from a clean tenant.
      try {
        await testStep('vm-delete-provisioning', `Delete leftover VM "${vmName}"`, () =>
          deleteVmIfPresent(page, vmName),
        );
      } catch (error) {
        logProgress(
          'vm-delete-provisioning',
          `Cleanup of VM "${vmName}" failed: ${error instanceof Error ? error.message : String(error)}`,
        );
      }
    }
  }
});
