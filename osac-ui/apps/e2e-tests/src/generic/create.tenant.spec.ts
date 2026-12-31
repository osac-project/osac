import { test } from '@playwright/test';

import { logout, openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { openTenantsPage } from '../../../../libs/test-utils/src/main.page';
import { createTenantAdminRoleBinding } from '../../../../libs/test-utils/src/role_bindings.page';
import { createSshKey } from '../../../../libs/test-utils/src/secrets.page';
import { withGeneratedSshKeyPair } from '../../../../libs/test-utils/src/ssh_key_pair';
import {
  createTenant,
  expectDefaultTenants,
  expectTenantNotToExist,
  expectTenantToBeSynced,
  expectTenantToExist,
  loginWithStagedTenantPassword,
  openCreateTenantPage,
  readTenantCredentials,
  tenantCredentialsFilePath,
  tenantReplacementPassword,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  markSshKeyCreationStarted,
  readTenantRunState,
  writeSshKeyRunState,
  writeTenantRunState,
} from '../shared/run_state';
import {
  catalogTestRunId,
  storageTierTestData,
  tenantNameOrSkip,
  tenantPassword,
  vmSshKeyFile,
} from '../shared/test_data';
import { prepareVmTenant } from '../shared/vm_tenant_setup';

test('creates a tenant from the Administration tenants page', async ({ page }) => {
  // Allow backend reconciliation and tenant-admin provisioning waits to complete.
  test.setTimeout(720_000);
  const configuredTenantName = tenantNameOrSkip();
  if (!configuredTenantName) {
    logProgress('tenant-create', 'Skipped: tenant_name is not configured.');
    return;
  }
  logProgress('tenant-create', `Starting flow for "${configuredTenantName}".`);

  await testStep('tenant-create', 'Log in as the admin test user', async () => {
    await openAndLogin(
      page,
      '/',
      process.env.OSAC_ADMIN_USERNAME ?? '',
      process.env.OSAC_ADMIN_PASSWORD ?? '',
      'admin',
    );
  });

  await testStep('tenant-create', 'Open Administration > Tenants', async () => {
    await openTenantsPage(page);
  });

  await testStep('tenant-create', 'Verify default tenants are synced', async () => {
    await expectDefaultTenants(page);
  });

  await testStep(
    'tenant-create',
    `Verify tenant "${configuredTenantName}" does not exist before creation`,
    async () => {
      await expectTenantNotToExist(page, configuredTenantName);
    },
  );

  await testStep('tenant-create', `Create tenant "${configuredTenantName}"`, async () => {
    await openCreateTenantPage(page);
    await createTenant(page, configuredTenantName, (tenant) =>
      writeTenantRunState(catalogTestRunId, tenant),
    );
  });
  await testStep(
    'tenant-create',
    `Verify tenant "${configuredTenantName}" exists after creation`,
    () => expectTenantToExist(page, configuredTenantName),
  );
  await testStep(
    'tenant-create',
    `Verify tenant "${configuredTenantName}" is Synced after creation`,
    () => expectTenantToBeSynced(page, configuredTenantName),
  );

  const vmTenant = test.info().project.name === 'vmaas-full-flow-pre-resource-base';
  if (vmTenant) {
    await testStep(
      'tenant-create',
      'Prepare VM quota and wait for default networking',
      async () => {
        const tenant = await readTenantRunState(catalogTestRunId);
        if (!tenant || tenant.id !== configuredTenantName || !storageTierTestData.name) {
          throw new Error('VM setup requires a run-owned tenant and a configured storage tier.');
        }
        await prepareVmTenant(page, tenant, storageTierTestData.name);
      },
    );
  }

  const credentialsFile = tenantCredentialsFilePath(configuredTenantName);
  const tenantCredentials = await testStep(
    'tenant-create',
    'Read generated tenant break-glass credentials',
    () => readTenantCredentials(credentialsFile),
  );

  const replacementPassword = tenantReplacementPassword(tenantPassword);
  await testStep('tenant-create', 'Log in with the generated tenant credentials', async () => {
    await logout(page);
    logProgress(
      'tenant-create',
      tenantPassword?.trim()
        ? 'Using the configured replacement password for the tenant login.'
        : 'Using a generated replacement password for the tenant login.',
    );
    await loginWithStagedTenantPassword(credentialsFile, replacementPassword, () =>
      openAndLogin(
        page,
        '/',
        tenantCredentials.username,
        tenantCredentials.password,
        'tenant_type',
        replacementPassword,
      ),
    );
  });

  const tenantAdminCredentials = await testStep(
    'tenant-create',
    'Read updated tenant credentials',
    () => readTenantCredentials(credentialsFile),
  );

  await testStep(
    'tenant-create',
    'Log in as the provider admin to grant tenant access',
    async () => {
      await logout(page);
      await openAndLogin(
        page,
        '/',
        process.env.OSAC_ADMIN_USERNAME ?? '',
        process.env.OSAC_ADMIN_PASSWORD ?? '',
        'admin',
      );
    },
  );

  await testStep(
    'tenant-create',
    `Grant tenant-admin permissions to "${tenantAdminCredentials.username}" through the UI`,
    () => createTenantAdminRoleBinding(page, configuredTenantName, tenantAdminCredentials.username),
  );

  await testStep(
    'tenant-create',
    'Log in with the generated tenant-admin credentials',
    async () => {
      await logout(page);
      await openAndLogin(
        page,
        '/',
        tenantAdminCredentials.username,
        tenantAdminCredentials.password,
        'tenant_admin',
      );
    },
  );

  await testStep(
    'tenant-create',
    `Create SSH public-key Secret for tenant "${configuredTenantName}"`,
    () =>
      withGeneratedSshKeyPair(
        async ({ publicKey }) => {
          await markSshKeyCreationStarted(catalogTestRunId);
          await createSshKey(
            page,
            configuredTenantName,
            `${configuredTenantName}-${catalogTestRunId}-ssh-key`,
            publicKey,
            (key) => writeSshKeyRunState(catalogTestRunId, key),
          );
        },
        { retainPrivateKeyAt: vmTenant ? vmSshKeyFile : undefined },
      ),
  );
});
