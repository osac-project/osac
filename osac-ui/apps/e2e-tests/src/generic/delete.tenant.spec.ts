import { expect, test } from '@playwright/test';
import { access } from 'node:fs/promises';

import { logout, openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { openTenantsPage } from '../../../../libs/test-utils/src/main.page';
import { deleteSshKey, expectTenantVmsDeleted } from '../../../../libs/test-utils/src/secrets.page';
import {
  deleteTenant,
  expectTenantNotToExist,
  expectTenantToExist,
  getTenantFromBrowser,
  readTenantCredentials,
  removeTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  getTenantSshKeyForCleanup,
  readTenantRunState,
  removeSshKeyRunState,
  removeTenantRunState,
  removeVmRunState,
  removeVmaasFullFlowRunState,
} from '../shared/run_state';
import {
  catalogTestRunId,
  provisioningVmTestName,
  resizeVmTestName,
  tenantNameOrSkip,
  vmTestName,
} from '../shared/test_data';

test('deletes the requested tenant', async ({ page }) => {
  // Allow the 300-second backend deletion wait plus login and UI actions to complete.
  test.setTimeout(420_000);
  const configuredTenantName = tenantNameOrSkip();
  if (!configuredTenantName) {
    logProgress('tenant-delete', 'Skipped: tenant_name is not configured.');
    return;
  }
  const createdTenant = await readTenantRunState(catalogTestRunId);
  const fullMode = (process.env.OSAC_VM_FLOW_MODE ?? 'full') === 'full';
  if (!createdTenant && fullMode) {
    logProgress('tenant-delete', 'No tenant creation was recorded for this run.');
    return;
  }
  if (!createdTenant) {
    throw new Error('Tenant deletion requires the original run-owned tenant identity.');
  }
  logProgress('tenant-delete', `Starting flow for "${configuredTenantName}".`);

  await testStep('tenant-delete', 'Log in as the admin test user', async () => {
    await openAndLogin(
      page,
      '/',
      process.env.OSAC_ADMIN_USERNAME ?? '',
      process.env.OSAC_ADMIN_PASSWORD ?? '',
      'admin',
    );
  });

  await testStep('tenant-delete', 'Open Administration > Tenants', async () => {
    await openTenantsPage(page);
  });

  const credentialsFile = tenantCredentialsFilePath(configuredTenantName);
  const tenant = await getTenantFromBrowser(page, configuredTenantName);
  if (
    createdTenant.id !== configuredTenantName ||
    (tenant && tenant.creationTimestamp !== createdTenant.creationTimestamp)
  ) {
    throw new Error('The current tenant does not match the tenant created by this run.');
  }
  if (!tenant) {
    await removeTenantCredentials(configuredTenantName);
    await removeTenantRunState(catalogTestRunId);
    await removeSshKeyRunState(catalogTestRunId);
    await removeVmRunState(catalogTestRunId, vmTestName);
    await removeVmRunState(catalogTestRunId, resizeVmTestName);
    await removeVmRunState(catalogTestRunId, provisioningVmTestName);
    await removeVmaasFullFlowRunState();
    return;
  }

  await testStep(
    'tenant-delete',
    `Verify tenant "${configuredTenantName}" exists before deletion`,
    () => expectTenantToExist(page, configuredTenantName),
  );
  const sshKey = await getTenantSshKeyForCleanup(catalogTestRunId, createdTenant);
  if (sshKey) {
    const credentials = await readTenantCredentials(credentialsFile);
    await testStep('tenant-delete', 'Log in as the tenant admin for SSH-key cleanup', async () => {
      await logout(page);
      await openAndLogin(page, '/', credentials.username, credentials.password, 'tenant_admin');
    });
    await testStep('tenant-delete', 'Delete the run-owned SSH key after all VMs are absent', () =>
      deleteSshKey(page, sshKey),
    );
    await testStep('tenant-delete', 'Return to the provider admin for tenant cleanup', async () => {
      await logout(page);
      await openAndLogin(
        page,
        '/',
        process.env.OSAC_ADMIN_USERNAME ?? '',
        process.env.OSAC_ADMIN_PASSWORD ?? '',
        'admin',
      );
      await openTenantsPage(page);
      const current = await getTenantFromBrowser(page, configuredTenantName);
      if (!current || current.creationTimestamp !== createdTenant.creationTimestamp) {
        throw new Error('Tenant identity changed during SSH-key cleanup; refusing deletion.');
      }
    });
  } else {
    await testStep('tenant-delete', 'Verify no tenant VMs exist before cleanup', () =>
      expectTenantVmsDeleted(page, configuredTenantName),
    );
  }
  await testStep('tenant-delete', `Delete tenant "${configuredTenantName}"`, () =>
    deleteTenant(page, configuredTenantName),
  );
  await testStep(
    'tenant-delete',
    `Verify tenant "${configuredTenantName}" does not exist after deletion`,
    () => expectTenantNotToExist(page, configuredTenantName),
  );
  await testStep('tenant-delete', `Verify tenant credential file is removed after deletion`, () =>
    expect(access(credentialsFile)).rejects.toThrow(),
  );
  await testStep('tenant-delete', 'Remove VMaaS full-flow run state', async () => {
    await removeTenantRunState(catalogTestRunId);
    await removeSshKeyRunState(catalogTestRunId);
    await removeVmRunState(catalogTestRunId, vmTestName);
    await removeVmRunState(catalogTestRunId, resizeVmTestName);
    await removeVmRunState(catalogTestRunId, provisioningVmTestName);
    await removeVmaasFullFlowRunState();
  });
});
