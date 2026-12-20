import { test } from '@playwright/test';
import { access } from 'node:fs/promises';

import {
  deleteRecordedProvisioningVm,
  readProvisioningVmOwnership,
} from './provisioning_vm_ownership';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import { provisioningVmTestName, tenantNameOrSkip } from '../shared/test_data';

const flow = 'vm-delete-provisioning-teardown';
const vmName = provisioningVmTestName;

test(`removes the VM recorded by this run (${vmName})`, async ({ page }) => {
  test.setTimeout(600_000);
  const tenantName = tenantNameOrSkip();
  if (!tenantName) {
    logProgress(flow, 'Skipped: tenant_name is not configured.');
    return;
  }

  // Playwright runs this teardown even when a prerequisite failed and the spec
  // never started. Without a recorded instance there is nothing this run owns,
  // so a same-named VM from another run is left untouched.
  const ownership = await readProvisioningVmOwnership();
  if (!ownership) {
    logProgress(flow, 'Skipped: this run created no compute instance.');
    return;
  }
  if (ownership.tenantName !== tenantName) {
    logProgress(
      flow,
      `Skipped: the recorded instance belongs to tenant "${ownership.tenantName}", not "${tenantName}".`,
    );
    return;
  }

  const credentialsFile = tenantCredentialsFilePath(tenantName);
  try {
    await access(credentialsFile);
  } catch {
    logProgress(flow, 'Skipped: the tenant credentials from the create run were not found.');
    return;
  }

  const tenantCredentials = await testStep(flow, 'Read generated tenant credentials', () =>
    readTenantCredentials(credentialsFile),
  );
  await testStep(flow, 'Log in as the tenant admin', () =>
    openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
  );

  const outcome = await testStep(flow, `Clean up instance ${ownership.vmId}`, () =>
    deleteRecordedProvisioningVm(page, ownership, flow),
  );
  logProgress(flow, `Cleanup outcome: ${outcome}.`);
});
