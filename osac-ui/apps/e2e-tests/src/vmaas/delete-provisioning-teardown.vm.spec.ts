import { test } from '@playwright/test';
import { access } from 'node:fs/promises';

import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import { deleteVmIfPresent } from '../../../../libs/test-utils/src/vms.page';
import { provisioningVmTestName, tenantNameOrSkip } from '../shared/test_data';

const flow = 'vm-delete-provisioning-teardown';
const vmName = provisioningVmTestName;

test(`removes a leftover VM ${vmName}`, async ({ page }) => {
  test.setTimeout(600_000);
  const tenantName = tenantNameOrSkip();
  if (!tenantName) {
    logProgress(flow, 'Skipped: tenant_name is not configured.');
    return;
  }

  const credentialsFile = tenantCredentialsFilePath(tenantName);
  try {
    await access(credentialsFile);
  } catch {
    logProgress(flow, 'Skipped: the tenant credentials from a create run were not found.');
    return;
  }

  const tenantCredentials = await testStep(flow, 'Read generated tenant credentials', () =>
    readTenantCredentials(credentialsFile),
  );
  await testStep(flow, 'Log in as the tenant admin', () =>
    openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
  );

  const deleted = await testStep(flow, `Delete VM "${vmName}" if present`, () =>
    deleteVmIfPresent(page, vmName),
  );
  logProgress(
    flow,
    deleted ? `Removed the leftover VM "${vmName}".` : `VM "${vmName}" was already absent.`,
  );
});
