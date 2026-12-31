import { expect, test } from '@playwright/test';
import { access } from 'node:fs/promises';

import {
  expectComputeInstanceState,
  getComputeInstanceLastRestartedAt,
} from '../../../../libs/osac-cli/src/compute_instance';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  expectVmPowerButtons,
  openVmDetailsPage,
  openVmsPage,
  runVmPowerActionWithToast,
  selectVmListView,
  waitForVmDetailsStatus,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';
import { tenantNameOrSkip, vmTestName } from '../shared/test_data';

const runningButtons = { start: false, stop: true, restart: true };
const stoppedButtons = { start: true, stop: false, restart: false };
const stoppedRestartExplanation =
  'Restart isn’t available while the VM is stopped. Use Start to power it on.';

test(`stops, starts and restarts VM ${vmTestName}, disabling Restart while stopped`, async ({
  page,
}) => {
  // Five UI status waits and four CLI state polls may each take three minutes.
  // Allow eight minutes for restart confirmation and five for login and actions.
  test.setTimeout(2_400_000);
  const tenantName = tenantNameOrSkip();
  if (!tenantName) {
    logProgress('vm-lifecycle', 'Skipped: tenant_name is not configured.');
    return;
  }

  const credentialsFile = tenantCredentialsFilePath(tenantName);
  try {
    await access(credentialsFile);
  } catch {
    test.skip(true, 'Tenant credentials were not found; run the full flow first.');
    return;
  }

  logProgress('vm-lifecycle', `Starting flow for "${vmTestName}".`);
  const tenantCredentials = await testStep(
    'vm-lifecycle',
    'Read generated tenant credentials',
    () => readTenantCredentials(credentialsFile),
  );

  await testStep('vm-lifecycle', 'Log in as the tenant user', () =>
    openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
  );

  await testStep('vm-lifecycle', `Open VM "${vmTestName}" details`, async () => {
    await openVmsPage(page);
    await openVmDetailsPage(page, vmTestName);
  });

  // A retry after a failed attempt can find the VM still stopped, so start it
  // again before the checks instead of waiting for Running forever.
  await testStep('vm-lifecycle', 'Start the VM if a previous attempt left it stopped', async () => {
    const status = await waitForVmDetailsStatus(page, vmTestName, ['Running', 'Stopped']);
    if (status === 'Stopped') {
      logProgress('vm-lifecycle', 'The VM is stopped; starting it before the checks.');
      await runVmPowerActionWithToast(page, vmTestName, 'start');
    }
  });

  await testStep(
    'vm-lifecycle',
    'Verify the VM is Running with Stop and Restart enabled',
    async () => {
      await waitForVmToBeRunning(page, vmTestName);
      await expectVmPowerButtons(page, runningButtons);
      await expectComputeInstanceState(tenantName, vmTestName, 'RUNNING');
    },
  );

  await testStep('vm-lifecycle', 'Stop the VM', () =>
    runVmPowerActionWithToast(page, vmTestName, 'stop'),
  );
  await testStep('vm-lifecycle', 'Verify the VM is Stopped with only Start enabled', async () => {
    await waitForVmDetailsStatus(page, vmTestName, 'Stopped');
    await expectVmPowerButtons(page, stoppedButtons);
    await expectComputeInstanceState(tenantName, vmTestName, 'STOPPED');
  });

  await testStep('vm-lifecycle', 'Read the disabled Restart tooltip on VM details', async () => {
    const restart = page.getByRole('button', { name: 'Restart', exact: true });
    await expect(restart).toBeDisabled();
    await page.getByRole('button', { name: 'Start', exact: true }).focus();
    await page.keyboard.press('Tab');
    await expect(restart).toBeFocused();
    const tooltip = page.getByRole('tooltip');
    await expect(tooltip).toBeVisible();
    await expect(tooltip).toHaveText(stoppedRestartExplanation);
  });

  await testStep('vm-lifecycle', 'Read the disabled Restart tooltip in VM actions', async () => {
    await openVmsPage(page);
    await selectVmListView(page);
    await page
      .getByRole('button', { name: `Actions for ${vmTestName}`, exact: true })
      .press('Enter');

    const menu = page.getByRole('menu');
    const restart = menu.getByRole('menuitem', { name: 'Restart', exact: true });
    await expect(restart).toBeDisabled();
    await menu.getByRole('menuitem', { name: 'Start', exact: true }).focus();
    await page.keyboard.press('ArrowDown');
    await expect(restart).toBeFocused();
    const tooltip = page.getByRole('tooltip');
    await expect(tooltip).toBeVisible();
    await expect(tooltip).toHaveText(stoppedRestartExplanation);

    await page.keyboard.press('Escape');
    await openVmDetailsPage(page, vmTestName);
  });

  await testStep('vm-lifecycle', 'Start the VM', () =>
    runVmPowerActionWithToast(page, vmTestName, 'start'),
  );
  await testStep('vm-lifecycle', 'Verify the VM is Running again', async () => {
    await waitForVmToBeRunning(page, vmTestName);
    await expectVmPowerButtons(page, runningButtons);
    await expectComputeInstanceState(tenantName, vmTestName, 'RUNNING');
  });

  const lastRestartedAt = await testStep('vm-lifecycle', 'Record the last restart time', () =>
    getComputeInstanceLastRestartedAt(tenantName, vmTestName),
  );
  await testStep('vm-lifecycle', 'Restart the VM', () =>
    runVmPowerActionWithToast(page, vmTestName, 'restart'),
  );
  // The details page shows no restart time, so confirm through the API that
  // the controller processed this restart request.
  await testStep('vm-lifecycle', 'Verify the controller processed the restart', () =>
    expect
      .poll(
        async () => {
          // A failed CLI read or a missing timestamp counts as "not changed yet".
          try {
            return (
              (await getComputeInstanceLastRestartedAt(tenantName, vmTestName)) ?? lastRestartedAt
            );
          } catch {
            return lastRestartedAt;
          }
        },
        {
          message: `Wait for VM '${vmTestName}' status.last_restarted_at to advance`,
          // AAP can wait five minutes for the VMI, plus job and feedback time.
          timeout: 480_000,
          intervals: [2_000, 5_000],
        },
      )
      .not.toBe(lastRestartedAt),
  );
  await testStep('vm-lifecycle', 'Verify the VM is Running after the restart', async () => {
    await waitForVmToBeRunning(page, vmTestName);
    await expectVmPowerButtons(page, runningButtons);
    await expectComputeInstanceState(tenantName, vmTestName, 'RUNNING');
  });
});
