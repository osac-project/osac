import { expect, test } from '@playwright/test';
import { access, rm } from 'node:fs/promises';

import { expectVmSshLogin } from './vm_ssh';
import { VmCreatePage } from '../../../../libs/locators/vms';
import {
  expectComputeInstanceCatalogItem,
  expectComputeInstanceCreation,
} from '../../../../libs/osac-cli/src/compute_instance';
import { tenantSshKeyName } from '../../../../libs/osac-cli/src/secret';
import {
  launchCatalogItem,
  openCatalogItemDetails,
} from '../../../../libs/test-utils/src/catalog.page';
import { selectOption } from '../../../../libs/test-utils/src/general/form_controls';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { openCatalogPage } from '../../../../libs/test-utils/src/main.page';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
  tenantSshKeyFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  expectCreatedVmDetails,
  expectCreatedVmInList,
  expectVmDetailsPage,
  expectVmDetailsToBeRunning,
  getVmDetailsId,
  openVmDetailsPage,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';
import {
  catalogTestData,
  instanceTypeTestData,
  storageTierTestData,
  tenantNameOrSkip,
  vmTestName,
} from '../shared/test_data';

const vmName = vmTestName;
const cloudInit = '#cloud-config\nruncmd:\n  - echo vm-e2e';

let sshKeyFile: string | undefined;

test.afterEach(async () => {
  const { status, retry, project } = test.info();
  // Playwright retries this test without rerunning tenant setup.
  if ((status === 'failed' || status === 'timedOut') && retry < project.retries) {
    return;
  }
  if (sshKeyFile) {
    await rm(sshKeyFile, { force: true });
    sshKeyFile = undefined;
  }
});

test('tenant creates a VM from the published catalog item', async ({ page }) => {
  test.setTimeout(420_000);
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

  const key = tenantSshKeyFilePath(tenantName);
  await access(key).catch(() => {
    throw new Error('VM SSH key unavailable. Run vm-flow with its tenant setup dependency.');
  });
  sshKeyFile = key;

  logProgress('catalog-launch', `Starting flow for "${catalogTestData.name}".`);
  const tenantCredentials = await testStep(
    'catalog-launch',
    'Read generated tenant credentials',
    () => readTenantCredentials(credentialsFile),
  );

  await testStep('catalog-launch', 'Log in as the tenant user', () =>
    openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
  );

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
    const selectedProject = await selectOption(page, VmCreatePage.project, /.*/);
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
    'Select an SSH key and enter cloud-init user-data',
    async () => {
      const selectedSshKey = await selectOption(
        page,
        VmCreatePage.sshPublicKey,
        tenantSshKeyName(tenantName),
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
    await page.getByRole(...VmCreatePage.create).click();
    await expectVmDetailsPage(page, vmName);
  });

  await testStep('catalog-launch', 'Verify the VM catalog reference', () =>
    expectComputeInstanceCatalogItem(tenantName, vmName, catalogItemId),
  );

  await testStep('catalog-launch', `Verify the VM "${vmName}" reaches Running`, () =>
    waitForVmToBeRunning(page, vmName),
  );

  const vmId = getVmDetailsId(page);
  const vm = await testStep(
    'catalog-launch',
    'Verify VM configuration, status and IPs through the CLI',
    () =>
      expectComputeInstanceCreation(tenantName, vmName, {
        id: vmId,
        instanceType: instanceTypeTestData.name,
        diskImage: catalogTestData.fields.diskImage.name,
      }),
  );

  await testStep('catalog-launch', 'Compare the VM list row with the CLI', async () => {
    await openVmsPage(page);
    await expectCreatedVmInList(page, vm);
  });

  await testStep('catalog-launch', 'Compare the VM details with the CLI', async () => {
    await openVmDetailsPage(page, vm.name);
    expect(getVmDetailsId(page)).toBe(vmId);
    await expectVmDetailsToBeRunning(page);
    await expectCreatedVmDetails(page, vm);
  });

  await testStep('catalog-launch', 'Log in to the VM with the registered SSH key', () =>
    expectVmSshLogin(vm.externalIp, key),
  );
});
