import { type Browser, type BrowserContext, type Page, expect, test } from '@playwright/test';
import { randomUUID } from 'node:crypto';
import { rename, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import { StorageTenantFixture } from './storage_tenant_fixture';
import { VmCreatePage } from '../../../../../libs/locators/vms';
import {
  launchCatalogItem,
  openCatalogItemDetails,
} from '../../../../../libs/test-utils/src/catalog.page';
import { connectPost } from '../../../../../libs/test-utils/src/general/connect';
import { selectOption } from '../../../../../libs/test-utils/src/general/form_controls';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';
import { openCatalogPage } from '../../../../../libs/test-utils/src/main.page';
import {
  deleteVm,
  expectVmDetailsPage,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../../libs/test-utils/src/vms.page';

const computeApi = '/api/fulfillment/osac.public.v1.ComputeInstances';
const volumeApi = '/api/fulfillment/osac.public.v1.Volumes';
const createPath = `${computeApi}/Create`;
const bootDiskGib = '20';
const additionalDiskGib = '5';
const lifecycleTimeout = 600_000;
interface VmOwnership {
  page: Page;
  vmName: string;
  vmId?: string;
  tenant?: string;
  expectedTenant?: string;
  project?: string;
  path: string;
  submitted: boolean;
}

let ownership: VmOwnership[] = [];
let secondContext: BrowserContext | undefined;
let tenants: StorageTenantFixture[] = [];

interface ComputeRecord {
  id?: string;
  metadata?: { name?: string; tenant?: string; project?: string };
  status?: {
    volumes?: { diskKey?: string; volumeId?: string }[];
  };
}

interface VolumeRecord {
  id?: string;
  metadata?: { name?: string };
  spec?: { sizeGib?: string; storageTier?: string };
}

const configured = () => ({
  username: process.env.OSAC_STORAGE_E2E_USERNAME ?? '',
  password: process.env.OSAC_STORAGE_E2E_PASSWORD ?? '',
  catalog: process.env.OSAC_STORAGE_E2E_CATALOG ?? '',
  project: process.env.OSAC_STORAGE_E2E_PROJECT ?? '',
  instanceType: process.env.OSAC_STORAGE_E2E_INSTANCE_TYPE ?? '',
  diskImage: process.env.OSAC_STORAGE_E2E_DISK_IMAGE ?? '',
  tier: process.env.OSAC_STORAGE_E2E_TIER ?? '',
});

type StorageConfig = ReturnType<typeof configured> & {
  sshKey?: string;
  tenant?: string;
  sessionReady?: boolean;
};

const prepareConfig = async (
  browser: Browser,
  page: Page,
  config: StorageConfig,
): Promise<StorageConfig> => {
  if (process.env.OSAC_STORAGE_E2E_AUTO_TENANTS !== 'true') {
    return config;
  }
  const settings = {
    baseURL: process.env.OSAC_UI_BASE_URL ?? '',
    adminUsername: process.env.OSAC_ADMIN_USERNAME ?? '',
    adminPassword: process.env.OSAC_ADMIN_PASSWORD ?? '',
    idpURL: process.env.OSAC_STORAGE_E2E_IDP_URL ?? '',
    idpUsername: process.env.OSAC_STORAGE_E2E_IDP_ADMIN_USERNAME ?? '',
    idpPassword: process.env.OSAC_STORAGE_E2E_IDP_ADMIN_PASSWORD ?? '',
    storageTier: config.tier,
    ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
  };
  test.skip(
    !settings.baseURL ||
      !settings.adminUsername ||
      !settings.adminPassword ||
      !settings.idpURL ||
      !settings.idpUsername ||
      !settings.idpPassword ||
      !config.catalog ||
      !config.instanceType ||
      !config.diskImage ||
      !config.tier,
    'Automatic tenant setup requires provider and identity-provider credentials and VM prerequisites.',
  );
  test.skip(
    process.env.OSAC_STORAGE_E2E_ALLOW_CREATE_DELETE !== 'true',
    'Explicit authorization to create and delete run-owned resources is required.',
  );
  test.skip(
    process.env.OSAC_STORAGE_E2E_ALLOW_TENANT_QUOTAS !== 'true',
    'Tenant quota overrides and default networking require separate authorization.',
  );
  const tenant = new StorageTenantFixture(browser, page, settings);
  tenants.push(tenant);
  const credentials = await tenant.setup();
  return {
    ...config,
    ...credentials,
    project: config.project || 'Root',
    sshKey: tenant.sshName,
    tenant: tenant.name,
    sessionReady: true,
  };
};

const readVm = async (page: Parameters<typeof connectPost>[0], id: string) => {
  const response = await connectPost<{ object?: ComputeRecord }>(page, `${computeApi}/Get`, { id });
  if (!response.object || response.object.id !== id) {
    throw new Error('The tenant public API did not return the requested VM.');
  }
  return response.object;
};

const recordVm = async (
  record: VmOwnership,
  state: 'create-pending' | 'created' | 'deleted',
  initial = false,
): Promise<void> => {
  const { vmName, vmId, tenant, expectedTenant, project } = record;
  const contents = JSON.stringify({ vmName, vmId, tenant, expectedTenant, project, state });
  if (initial) {
    await writeFile(record.path, contents, { mode: 0o600, flag: 'wx' });
    return;
  }
  const pending = `${record.path}.${randomUUID()}.pending`;
  await writeFile(pending, contents, { mode: 0o600, flag: 'wx' });
  await rename(pending, record.path);
};

const deleteOwnedVm = async (record: VmOwnership): Promise<void> => {
  const { page } = record;
  if (!record.vmId) {
    if (record.submitted) {
      throw new Error(`VM creation outcome is uncertain; inspect ${record.path} before cleanup.`);
    }
    return;
  }
  const { vmId, vmName, tenant, expectedTenant, project } = record;
  process.stderr.write(`VM cleanup record: ${record.path}\n`);
  if (!tenant || project === undefined || (expectedTenant && tenant !== expectedTenant)) {
    throw new Error('Created VM ownership metadata is incomplete; cleanup refused.');
  }
  const owned = await readVm(page, vmId);
  if (
    owned.metadata?.name !== vmName ||
    owned.metadata?.tenant !== tenant ||
    (owned.metadata?.project ?? '') !== project
  ) {
    throw new Error('Recorded VM identity did not match; cleanup refused.');
  }
  await page.goto(`/vms/${encodeURIComponent(vmId)}`);
  await expectVmDetailsPage(page, vmName);
  await deleteVm(page, vmName);
  await expect
    .poll(
      () =>
        page.evaluate(
          async ({ path, id }) => {
            const controller = new AbortController();
            const timer = setTimeout(() => controller.abort(), 30_000);
            try {
              const response = await fetch(path, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json', 'Connect-Protocol-Version': '1' },
                body: JSON.stringify({ id }),
                signal: controller.signal,
              });
              if (response.status === 404) {
                const body: unknown = await response.json().catch(() => null);
                if (
                  typeof body !== 'object' ||
                  body === null ||
                  !('code' in body) ||
                  body.code !== 'not_found' ||
                  'object' in body
                ) {
                  throw new Error('VM absence could not be verified.');
                }
                return 'absent';
              }
              if (response.status !== 200) {
                throw new Error(`VM Get returned HTTP ${response.status}`);
              }
              return 'present';
            } finally {
              clearTimeout(timer);
            }
          },
          { path: `${computeApi}/Get`, id: vmId },
        ),
      { timeout: 180_000, intervals: [1_000, 2_000, 5_000] },
    )
    .toBe('absent');
  await recordVm(record, 'deleted');
};

test.afterEach(async () => {
  const records = ownership;
  ownership = [];
  const errors: unknown[] = [];
  for (const record of records.reverse()) {
    try {
      await deleteOwnedVm(record);
    } catch (error) {
      errors.push(error);
    }
  }
  const ownedTenants = tenants;
  tenants = [];
  const retainTenants = errors.length > 0;
  for (const tenant of ownedTenants.reverse()) {
    try {
      if (retainTenants) {
        process.stderr.write(`Tenant retained for recovery: ${tenant.journal}\n`);
        await tenant.dispose();
      } else {
        await tenant.cleanup();
      }
    } catch (error) {
      process.stderr.write(`Tenant recovery record: ${tenant.journal}\n`);
      errors.push(error);
    }
  }
  try {
    await secondContext?.close();
  } catch (error) {
    errors.push(error);
  } finally {
    secondContext = undefined;
  }
  if (errors.length) {
    throw new AggregateError(errors, 'One or more run-owned VM cleanup operations failed.');
  }
});

const checkRegisteredStorage = async (
  page: Page,
  additionalDisks: number,
  config: StorageConfig = configured(),
): Promise<{ vmName: string; vmId: string; tenant: string; volumeIds: string[] }> => {
  test.skip(
    [
      config.username,
      config.password,
      config.project,
      config.catalog,
      config.instanceType,
      config.diskImage,
      config.tier,
    ].some((value) => !value),
    'Tenant-user credentials, project, catalog, disk image, instance type and LVMS tier are required.',
  );
  test.skip(
    process.env.OSAC_STORAGE_E2E_ALLOW_CREATE_DELETE !== 'true',
    'Explicit authorization to create and delete run-owned VMs is required.',
  );
  test.skip(
    additionalDisks > 1 && process.env.OSAC_STORAGE_E2E_ALLOW_SIX_DISKS !== 'true',
    'A supported six-disk fixture with verified quota and capacity is required.',
  );

  const vmName = `storage-e2e-${randomUUID().replace(/-/g, '').slice(0, 16)}`;
  const ownershipFile = path.join(
    process.env.OSAC_STORAGE_E2E_RUN_DIR ?? tmpdir(),
    `${vmName}-ownership.json`,
  );
  const owned: VmOwnership = {
    page,
    vmName,
    expectedTenant: config.tenant,
    path: ownershipFile,
    submitted: false,
  };
  ownership.push(owned);

  {
    if (!config.sessionReady) {
      await openAndLogin(page, '/', config.username, config.password, 'tenant_user');
    }
    await openCatalogPage(page);
    await openCatalogItemDetails(page, config.catalog);
    await launchCatalogItem(page, config.catalog);
    await selectOption(page, VmCreatePage.project, config.project, 0, true);
    await page.locator(...VmCreatePage.vmName).fill(vmName);
    await page.getByRole(...VmCreatePage.next).click();

    await expect(page.locator(...VmCreatePage.diskImage)).toBeVisible();
    if (await page.locator(...VmCreatePage.diskImage).isEnabled()) {
      const linuxCard = page
        .getByRole('radiogroup', { name: 'Select guest operating system' })
        .locator('.pf-v6-c-card')
        .filter({ hasText: 'Linux-based guest operating systems' });
      await linuxCard.locator('label.pf-v6-c-radio__label').click();
      await expect(linuxCard.getByText('Selected', { exact: true })).toBeVisible();
      await selectOption(page, VmCreatePage.diskImage, config.diskImage, 0, true);
    }
    await selectOption(page, VmCreatePage.instanceType, config.instanceType);
    await page.getByRole(...VmCreatePage.next).click();
    await page.locator(...VmCreatePage.bootDisk).fill(bootDiskGib);
    await selectOption(page, VmCreatePage.bootStorageTier, config.tier, 0, true);
    for (let index = 0; index < additionalDisks; index += 1) {
      await page.getByRole(...VmCreatePage.addDisk).click();
      await page
        .locator(...VmCreatePage.additionalDiskSize)
        .nth(index)
        .fill(additionalDiskGib);
      await selectOption(page, VmCreatePage.storageTier, config.tier, index, true);
    }
    await page.getByRole(...VmCreatePage.next).click();
    await expect(page.locator(...VmCreatePage.useTenantDefaultNetwork)).toBeChecked();
    await page.getByRole(...VmCreatePage.next).click();
    await selectOption(
      page,
      VmCreatePage.sshPublicKey,
      config.sshKey ?? /^(?!No secret available$).+$/,
      0,
      Boolean(config.sshKey),
    );
    await page.getByRole(...VmCreatePage.next).click();

    // Preserve the unique name even if the server commits but its response is lost.
    await recordVm(owned, 'create-pending', true);
    const responsePromise = page
      .waitForResponse(
        (response) =>
          new URL(response.url()).pathname === createPath && response.request().method() === 'POST',
        { timeout: 60_000 },
      )
      .then(
        (response) => ({ response }),
        (error: unknown) => ({ error }),
      );
    owned.submitted = true;
    let clickError: unknown;
    try {
      await page.getByRole(...VmCreatePage.create).click();
    } catch (error) {
      clickError = error;
    }
    const outcome = await responsePromise;
    if ('error' in outcome) {
      throw clickError instanceof Error
        ? clickError
        : new Error('VM Create response was not observed.');
    }
    const { response } = outcome;
    if (!response.ok()) {
      throw new Error(`VM Create returned HTTP ${response.status()}.`);
    }
    const result = (await response.json()) as { object?: ComputeRecord };
    if (!result.object?.id) {
      throw new Error('The successful VM Create response did not contain an ID.');
    }
    const vmId = result.object.id;
    owned.vmId = vmId;
    await recordVm(owned, 'created');
    owned.tenant = result.object.metadata?.tenant;
    const request = response.request().postDataJSON() as {
      object?: { metadata?: { name?: string; project?: string } };
    };
    const requestedMetadata = request.object?.metadata;
    if (requestedMetadata?.name === vmName) {
      owned.project = requestedMetadata.project ?? '';
    }
    await recordVm(owned, 'created');
    if (
      result.object.metadata?.name !== vmName ||
      !owned.tenant ||
      (config.tenant && owned.tenant !== config.tenant) ||
      owned.project === undefined ||
      (result.object.metadata?.project ?? '') !== owned.project
    ) {
      throw new Error('Create response ownership metadata is incomplete or does not match.');
    }
    if (clickError) {
      throw clickError instanceof Error ? clickError : new Error('VM Create click failed.');
    }
    await expectVmDetailsPage(page, vmName);
    await waitForVmToBeRunning(page, vmName);

    await expect
      .poll(async () => (await readVm(page, vmId)).status?.volumes?.length ?? 0, {
        timeout: 180_000,
        intervals: [1_000, 2_000, 5_000],
      })
      .toBe(additionalDisks + 1);
    const vm = await readVm(page, vmId);
    const entries = vm.status?.volumes ?? [];
    expect(entries.map((entry) => entry.diskKey).sort()).toEqual([
      'boot',
      ...Array.from({ length: additionalDisks }, (_, index) => `disk-${index + 1}`),
    ]);
    expect(new Set(entries.map((entry) => entry.volumeId)).size).toBe(additionalDisks + 1);
    const volumes = await Promise.all(
      entries.map(async (entry) => {
        if (!entry.volumeId) {
          throw new Error('The registered disk has no Volume ID.');
        }
        const result = await connectPost<{ object?: VolumeRecord }>(page, `${volumeApi}/Get`, {
          id: entry.volumeId,
        });
        if (result.object?.id !== entry.volumeId || !result.object.spec) {
          throw new Error('The tenant public API did not return the registered Volume.');
        }
        const { sizeGib, storageTier } = result.object.spec;
        if (!sizeGib || !storageTier) {
          throw new Error('The registered Volume is missing its size or storage tier.');
        }
        expect(sizeGib).toBe(entry.diskKey === 'boot' ? bootDiskGib : additionalDiskGib);
        expect(storageTier).toBe(config.tier);
        return { entry, volume: result.object, sizeGib, storageTier };
      }),
    );

    const checkStorage = async () => {
      await expect(
        page.getByRole('heading', { name: `Storage (${additionalDisks + 1})` }),
      ).toBeVisible();
      const table = page.getByRole('grid', { name: 'Virtual machine volumes' });
      const checkRows = async (pageVolumes: typeof volumes) => {
        await expect(table.getByRole('row')).toHaveCount(pageVolumes.length + 1);
        for (const { entry, volume, sizeGib, storageTier } of pageVolumes) {
          const row = table.getByRole('row').filter({
            has: page.getByText(volume.metadata?.name || entry.volumeId || '', { exact: true }),
          });
          await expect(row).toHaveCount(1);
          await expect(row.getByText(`${sizeGib} GiB`, { exact: true })).toBeVisible();
          await expect(row.getByText(storageTier, { exact: true })).toBeVisible();
          await expect(row.getByText('Boot disk', { exact: true })).toHaveCount(
            entry.diskKey === 'boot' ? 1 : 0,
          );
        }
      };
      const names = volumes.map(({ entry, volume }) => volume.metadata?.name || entry.volumeId);
      expect(new Set(names).size).toBe(volumes.length);
      await checkRows(volumes.slice(0, 5));
      await expect(table.getByRole('columnheader', { name: 'Actions' })).toHaveCount(0);
      const section = page
        .getByRole('heading', { name: `Storage (${additionalDisks + 1})` })
        .locator('..')
        .locator('..');
      await expect(section.getByRole('button', { name: /^(add|edit|copy)\b/i })).toHaveCount(0);
      const pagination = section.locator('.osac-vm-detail-table-pagination');
      if (volumes.length > 5) {
        await expect(pagination).toBeVisible();
        await pagination.getByRole('button', { name: 'Go to next page' }).click();
        await checkRows(volumes.slice(5));
        await pagination.getByRole('button', { name: 'Go to previous page' }).click();
        await checkRows(volumes.slice(0, 5));
      } else {
        await expect(pagination).toHaveCount(0);
      }
      await expect(page.getByRole('grid', { name: 'Virtual machine conditions' })).toBeVisible();
    };
    await checkStorage();
    await page.reload();
    await checkStorage();
    await page.getByRole('button', { name: 'Storage help' }).click();
    const help = page.getByRole('dialog', { name: 'Storage', exact: true });
    await expect(help).toContainText('Disks come from virtual machine create');
    await expect(help).toContainText('You cannot add disks on this page after create');
    await expect(help).toContainText('Attached disks are deleted with the virtual machine');
    return {
      vmName,
      vmId,
      tenant: owned.tenant,
      volumeIds: entries.map(({ volumeId }) => volumeId ?? ''),
    };
  }
};

test('shows registered VM disks and read-only storage help', async ({ page, browser }) => {
  test.setTimeout(lifecycleTimeout * 2);
  const config = await prepareConfig(browser, page, configured());
  await checkRegisteredStorage(page, 1, config);
});

test('paginates six registered VM disks', async ({ page, browser }) => {
  test.setTimeout(lifecycleTimeout * 2);
  test.skip(
    process.env.OSAC_STORAGE_E2E_ALLOW_SIX_DISKS !== 'true',
    'A supported six-disk fixture with verified quota and capacity is required.',
  );
  const config = await prepareConfig(browser, page, configured());
  await checkRegisteredStorage(page, 5, config);
});

test('keeps registered VM storage isolated between tenants', async ({ page, browser }) => {
  test.setTimeout(1_200_000);
  const configuredFirst = configured();
  const configuredSecond = {
    ...configuredFirst,
    username: process.env.OSAC_STORAGE_E2E_SECOND_USERNAME ?? '',
    password: process.env.OSAC_STORAGE_E2E_SECOND_PASSWORD ?? '',
    project: process.env.OSAC_STORAGE_E2E_SECOND_PROJECT ?? '',
  };
  test.skip(
    process.env.OSAC_STORAGE_E2E_AUTO_TENANTS !== 'true' &&
      (Object.values(configuredFirst).some((value) => !value) ||
        Object.values(configuredSecond).some((value) => !value)),
    'Two independent tenant-user identities and their VM prerequisites are required.',
  );
  test.skip(
    process.env.OSAC_STORAGE_E2E_ALLOW_CREATE_DELETE !== 'true',
    'Explicit authorization to create and delete run-owned VMs is required.',
  );
  const baseURL = process.env.OSAC_UI_BASE_URL;
  if (!baseURL) {
    throw new Error('The UI base URL is required for the second browser context.');
  }

  const firstConfig = await prepareConfig(browser, page, configuredFirst);
  secondContext = await browser.newContext({
    baseURL,
    ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
  });
  const secondPage = await secondContext.newPage();
  const secondConfig = await prepareConfig(browser, secondPage, configuredSecond);
  if (firstConfig.username === secondConfig.username) {
    throw new Error('Isolation requires two distinct tenant-user identities.');
  }
  const first = await checkRegisteredStorage(page, 1, firstConfig);
  const second = await checkRegisteredStorage(secondPage, 1, secondConfig);
  if (first.tenant === second.tenant || first.vmId === second.vmId) {
    throw new Error('Isolation requires resources in two distinct tenants.');
  }

  const forbidden = [first.vmId, first.vmName, ...first.volumeIds];
  const captured: Promise<boolean>[] = [];
  secondPage.on('response', (response) => {
    const pathname = new URL(response.url()).pathname;
    if (
      response.ok() &&
      [`${computeApi}/Get`, `${computeApi}/List`, `${volumeApi}/Get`, `${volumeApi}/List`].includes(
        pathname,
      )
    ) {
      captured.push(
        response.text().then(
          (body) => forbidden.some((identifier) => body.includes(identifier)),
          () => true,
        ),
      );
    }
  });

  await openVmsPage(secondPage);
  await secondPage
    .getByRole('textbox', { name: 'Filter virtual machines by name' })
    .fill(first.vmName);
  await expect(
    secondPage.getByRole('heading', { name: 'No virtual machines match your filters' }),
  ).toBeVisible();
  const vmResponse = secondPage.waitForResponse(
    (response) => {
      if (
        new URL(response.url()).pathname !== `${computeApi}/Get` ||
        response.request().method() !== 'POST'
      ) {
        return false;
      }
      const requestBody = response.request().postDataJSON() as { id?: string } | null;
      return requestBody?.id === first.vmId;
    },
    { timeout: 30_000 },
  );
  await secondPage.goto(`/vms/${encodeURIComponent(first.vmId)}`);
  const deniedVm = await vmResponse;
  if (![403, 404].includes(deniedVm.status())) {
    throw new Error(`Cross-tenant VM access returned unexpected HTTP ${deniedVm.status()}.`);
  }
  await expect(secondPage.getByRole('heading', { name: first.vmName })).toHaveCount(0);
  await expect(secondPage.getByRole('grid', { name: 'Virtual machine volumes' })).toHaveCount(0);

  const volumeDenial = await secondPage.evaluate(
    async ({ path, id }) => {
      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), 30_000);
      try {
        const response = await fetch(path, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Connect-Protocol-Version': '1' },
          body: JSON.stringify({ id }),
          signal: controller.signal,
        });
        const body: unknown = await response.json().catch(() => null);
        const hasObject = typeof body === 'object' && body !== null && 'object' in body;
        const code =
          typeof body === 'object' && body !== null && 'code' in body ? body.code : undefined;
        return { status: response.status, hasObject, code };
      } finally {
        clearTimeout(timer);
      }
    },
    { path: `${volumeApi}/Get`, id: first.volumeIds[0] },
  );
  if (
    volumeDenial.hasObject ||
    !(
      (volumeDenial.status === 403 && volumeDenial.code === 'permission_denied') ||
      (volumeDenial.status === 404 && volumeDenial.code === 'not_found')
    )
  ) {
    throw new Error(`Cross-tenant Volume access was not denied (HTTP ${volumeDenial.status}).`);
  }
  const secondVolume = await connectPost<{ object?: VolumeRecord }>(
    secondPage,
    `${volumeApi}/Get`,
    {
      id: second.volumeIds[0],
    },
  );
  if (secondVolume.object?.id !== second.volumeIds[0]) {
    throw new Error('The second tenant could not read its own Volume.');
  }
  if ((await Promise.all(captured)).some(Boolean)) {
    throw new Error('A tenant response could not be inspected or exposed another tenant’s data.');
  }

  const firstVolume = await connectPost<{ object?: VolumeRecord }>(page, `${volumeApi}/Get`, {
    id: first.volumeIds[0],
  });
  if (firstVolume.object?.id !== first.volumeIds[0]) {
    throw new Error('The first tenant could not read its own Volume.');
  }
  await page.goto(`/vms/${encodeURIComponent(first.vmId)}`);
  await expectVmDetailsPage(page, first.vmName);
  await expect(page.getByRole('grid', { name: 'Virtual machine volumes' })).toBeVisible();
});
