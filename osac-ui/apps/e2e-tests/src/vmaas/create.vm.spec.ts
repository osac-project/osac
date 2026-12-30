import { expect, test } from '@playwright/test';
import { access, rm } from 'node:fs/promises';

import { submitRunVm } from './vm_run';
import { expectVmSshLogin, vmSshContext } from './vm_ssh';
import { VmCreatePage } from '../../../../libs/locators/vms';
import {
  expectComputeInstanceCatalogItem,
  expectComputeInstanceCreation,
} from '../../../../libs/osac-cli/src/compute_instance';
import {
  launchCatalogItem,
  openCatalogItemDetails,
} from '../../../../libs/test-utils/src/catalog.page';
import { selectOption } from '../../../../libs/test-utils/src/general/form_controls';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { openCatalogPage } from '../../../../libs/test-utils/src/main.page';
import { getOwnedSshKey } from '../../../../libs/test-utils/src/secrets.page';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  expectCreatedVmDetails,
  expectCreatedVmInList,
  expectVmDetailsToBeRunning,
  expectVmToBeRunning,
  getVmDetailsId,
  openVmDetailsPage,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';
import { readSshKeyRunState } from '../shared/run_state';
import {
  catalogTestData,
  catalogTestRunId,
  instanceTypeTestData,
  storageTierTestData,
  tenantNameOrSkip,
  vmHappyFlow,
  vmSshKeyFile,
  vmTestName,
} from '../shared/test_data';

const vmName = vmTestName;
const cloudInit = '#cloud-config\nruncmd:\n  - echo vm-e2e';

test.afterEach(async () => {
  if (!vmSshKeyFile) {
    return;
  }
  const { status, retry, project } = test.info();
  // Playwright retries this test without rerunning tenant setup.
  if ((status === 'failed' || status === 'timedOut') && retry < project.retries) {
    return;
  }
  await rm(vmSshKeyFile, { force: true });
});

test('tenant creates a VM from the published catalog item', async ({ page }) => {
  // Allow 300 s for creation and verification, plus 120 s for SSH login retries in the happy flow.
  test.setTimeout(vmHappyFlow ? 300_000 + 120_000 : 900_000);
  const tenantName = tenantNameOrSkip();
  if (!tenantName) {
    logProgress('catalog-launch', 'Skipped: tenant_name is not configured.');
    return;
  }

  const credentialsFile = tenantCredentialsFilePath(tenantName);
  try {
    await access(credentialsFile);
  } catch {
    test.skip(
      true,
      `Tenant credentials were not found at ${credentialsFile}; run the full flow first.`,
    );
    return;
  }

  const sshKeyFile = vmSshKeyFile;
  const ssh = sshKeyFile
    ? await testStep('catalog-launch', 'Check the VM SSH prerequisites', () =>
        vmSshContext(sshKeyFile),
      )
    : undefined;

  logProgress('catalog-launch', `Starting flow for "${catalogTestData.name}".`);
  const tenantCredentials = await testStep(
    'catalog-launch',
    'Read generated tenant credentials',
    () => readTenantCredentials(credentialsFile),
  );

  await testStep('catalog-launch', 'Log in as the tenant user', () =>
    openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
  );

  const sshKey = await readSshKeyRunState(catalogTestRunId);
  if (!sshKey || sshKey.tenant !== tenantName || !(await getOwnedSshKey(page, sshKey))) {
    throw new Error('VM creation requires the SSH key recorded by this run.');
  }

  await testStep('catalog-launch', 'Open the tenant Catalog', () => openCatalogPage(page));
  await testStep(
    'catalog-launch',
    `Select the published VM catalog item "${catalogTestData.name}"`,
    () => openCatalogItemDetails(page, catalogTestData.name),
  );
  const catalogItemId = await testStep('catalog-launch', 'Click Launch instance', () =>
    launchCatalogItem(page, catalogTestData.name),
  );

  const projectName = await testStep('catalog-launch', 'Set the project and VM name', async () => {
    const selectedProject = await selectOption(
      page,
      VmCreatePage.project,
      sshKey.projectName,
      0,
      true,
    );
    await page.locator(...VmCreatePage.vmName).fill(vmName);
    await page.getByRole(...VmCreatePage.next).click();
    return selectedProject;
  });

  await testStep(
    'catalog-launch',
    'Verify the Disk image field on the Compute configuration step',
    async () => {
      const diskImage = page.locator(...VmCreatePage.diskImage);
      await expect(diskImage).toBeVisible();
      if (await diskImage.isEnabled()) {
        await selectOption(page, VmCreatePage.diskImage, catalogTestData.fields.diskImage.name);
      }
    },
  );

  await testStep('catalog-launch', 'Select the Instance type', async () => {
    await selectOption(page, VmCreatePage.instanceType, new RegExp(instanceTypeTestData.name));
    await page.getByRole(...VmCreatePage.next).click();
  });

  await testStep('catalog-launch', 'Configure boot and additional disks', async () => {
    await page.locator(...VmCreatePage.bootDisk).fill('100');
    await selectOption(page, VmCreatePage.bootStorageTier, storageTierTestData.name);
    await page.getByRole(...VmCreatePage.addDisk).click();
    await page.locator(...VmCreatePage.additionalDiskSize).fill('30');
    await selectOption(page, VmCreatePage.storageTier, storageTierTestData.name);
    await page.getByRole(...VmCreatePage.next).click();
  });

  await testStep('catalog-launch', 'Configure default networking and external IP', async () => {
    await expect(page.locator(...VmCreatePage.useTenantDefaultNetwork)).toBeChecked();
    await page.locator(...VmCreatePage.autoExternalIp).check({ force: true });
    await page.getByRole(...VmCreatePage.next).click();
  });

  const sshKeyName = await testStep(
    'catalog-launch',
    'Select the run-owned SSH key and enter cloud-init user-data',
    async () => {
      const selectedSshKey = await selectOption(
        page,
        VmCreatePage.sshPublicKey,
        sshKey.name,
        0,
        true,
      );
      await page.locator(...VmCreatePage.cloudInit).fill(cloudInit);
      await page.getByRole(...VmCreatePage.next).click();
      return selectedSshKey;
    },
  );

  await testStep('catalog-launch', 'Verify the VM review page', async () => {
    await expect(page.getByRole(...VmCreatePage.configurationHeading)).toBeVisible();
    await expect(page.getByRole(...VmCreatePage.storageHeading)).toBeVisible();
    await expect(
      page.getByLabel('Configuration').getByText(catalogTestData.name, { exact: true }),
    ).toBeVisible();
    await expect(page.getByText(projectName, { exact: true })).toBeVisible();
    await expect(page.getByText(vmName, { exact: true })).toBeVisible();
    await expect(
      page.getByText(catalogTestData.fields.diskImage.name, { exact: true }),
    ).toBeVisible();
    await expect(page.getByText(new RegExp(instanceTypeTestData.name))).toBeVisible();
    await expect(page.getByText(sshKeyName, { exact: true })).toBeVisible();
    await expect(page.getByText('Tenant default', { exact: true })).toBeVisible();
    await expect(page.getByText('Yes', { exact: true })).toBeVisible();
    await expect(
      page.getByText('100 GiB, ' + storageTierTestData.name, { exact: true }),
    ).toBeVisible();
    await expect(
      page.getByText('30 GiB, ' + storageTierTestData.name, { exact: true }),
    ).toBeVisible();
    await expect(page.getByText(...VmCreatePage.userDataProvided)).toBeVisible();
    await expect(page.getByRole(...VmCreatePage.create)).toBeVisible();
  });

  await testStep('catalog-launch', `Submit the VM "${vmName}"`, async () => {
    await submitRunVm(page, catalogTestRunId, vmName, sshKey);
  });

  await testStep('catalog-launch', 'Verify the VM catalog reference', () =>
    expectComputeInstanceCatalogItem(tenantName, vmName, catalogItemId),
  );

  await testStep('catalog-launch', `Verify the VM "${vmName}" reaches Running`, () =>
    waitForVmToBeRunning(page, vmName, vmHappyFlow ? 180_000 : 600_000),
  );

  const vm = vmHappyFlow
    ? await testStep(
        'catalog-launch',
        'Verify VM configuration, status and IPs through the CLI',
        () =>
          expectComputeInstanceCreation(tenantName, {
            id: getVmDetailsId(page),
            name: vmName,
            instanceType: instanceTypeTestData.name,
            diskImage: catalogTestData.fields.diskImage.name,
          }),
      )
    : undefined;

  await testStep('catalog-launch', `Verify the VM "${vmName}" appears in the VM list`, async () => {
    await openVmsPage(page);
    const row = await expectVmToBeRunning(page, vmName, 60_000);
    if (vm) {
      vm.externalIp = await expectCreatedVmInList(row, tenantName, vm);
    }
  });

  await testStep('catalog-launch', `Verify the VM "${vmName}" details page`, async () => {
    await openVmDetailsPage(page, vmName);
    await expectVmDetailsToBeRunning(page);
    if (vm) {
      expect(getVmDetailsId(page)).toBe(vm.id);
      await expectCreatedVmDetails(page, tenantName, vm);
    }
  });

  if (vm && ssh) {
    await testStep('catalog-launch', 'Log in to the VM with the registered SSH key', () =>
      expectVmSshLogin(vm.id, ssh),
    );
  }
});
