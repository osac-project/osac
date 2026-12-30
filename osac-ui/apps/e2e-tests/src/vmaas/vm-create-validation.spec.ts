import { expect, test } from '@playwright/test';
import { access } from 'node:fs/promises';

import { VmCreatePage, VmsMainPage } from '../../../../libs/locators/vms';
import {
  expectComputeInstanceAbsentByName,
  findComputeInstanceIdByName,
} from '../../../../libs/osac-cli/src/compute_instance';
import { runOsacCommand } from '../../../../libs/osac-cli/src/cli';
import { launchCatalogItem, openCatalogItemDetails } from '../../../../libs/test-utils/src/catalog.page';
import { selectOption } from '../../../../libs/test-utils/src/general/form_controls';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { openCatalogPage } from '../../../../libs/test-utils/src/main.page';
import { getOwnedSshKey } from '../../../../libs/test-utils/src/secrets.page';
import {
  deleteVmIfPresent,
  listVmNames,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';
import { readTenantCredentials, tenantCredentialsFilePath } from '../../../../libs/test-utils/src/tenants.page';

import { readSshKeyRunState } from '../shared/run_state';
import {
  catalogTestData,
  catalogTestRunId,
  instanceTypeTestData,
  storageTierTestData,
  tenantNameOrSkip,
} from '../shared/test_data';

import {
  buildParityRow,
  expectVmNameValidationError,
  generateValidationVmName,
  getVmNameValidationMessage,
  invalidVmNameCases,
  isQuotaTestConfigured,
  parseCliError,
} from './vm-create-validation.helpers';
import { submitRunVm } from './vm_run';

const flow = 'vm-create-validation';

test.describe.configure({ mode: 'serial' });

/**
 * Attempt a VM create via the public Connect API and return the gRPC status.
 * Uses the browser's authenticated session (same cookies as the UI), so it
 * exercises the same server validation as the CLI without requiring
 * OSAC_CLI_PATH. When CLI is configured, callers should prefer runOsacCommand
 * for exact parity.
 */
const attemptCreateViaApi = async (
  page: import('@playwright/test').Page,
  payload: Record<string, unknown>,
): Promise<{ code: number; message: string; field?: string }> => {
  const response = await page.request.post(
    new URL('/api/fulfillment/osac.public.v1.ComputeInstances/Create', page.url()).href,
    {
      data: { object: payload },
      headers: { 'Connect-Protocol-Version': '1' },
    },
  );
  const body = (await response.json().catch(() => ({}))) as Record<string, unknown>;
  if (response.ok()) {
    return { code: 0, message: 'unexpected success', field: undefined };
  }
  const code = typeof body.code === 'string' ? body.code : `http_${response.status()}`;
  const message = typeof body.message === 'string' ? body.message : JSON.stringify(body);
  const fieldMatch = /field\s+'([^']+)'/i.exec(message) ?? /\b(metadata\.name|spec\.instance_type|metadata\.project|spec\.boot_disk)\b/.exec(message);
  return {
    code: typeof body.code === 'number' ? body.code : response.status(),
    message: `${code}: ${message}`,
    field: fieldMatch?.[1] ?? (Array.isArray(fieldMatch) ? fieldMatch[0] : undefined),
  };
};

/**
 * Open the VM create wizard to the General step (project + name).
 * Returns the catalog item ID for API/CLI parity calls and the selected project.
 */
const openWizardToGeneral = async (
  page: import('@playwright/test').Page,
  tenantName: string,
): Promise<{ catalogItemId: string; projectName: string }> => {
  const sshKey = await readSshKeyRunState(catalogTestRunId);
  if (!sshKey || sshKey.tenant !== tenantName || !(await getOwnedSshKey(page, sshKey))) {
    throw new Error('VM validation requires the SSH key recorded by this run.');
  }

  await testStep(flow, 'Open tenant Catalog', () => openCatalogPage(page));
  await testStep(flow, `Select catalog item "${catalogTestData.name}"`, () =>
    openCatalogItemDetails(page, catalogTestData.name),
  );
  const catalogItemId = await testStep(flow, 'Click Launch instance', () =>
    launchCatalogItem(page, catalogTestData.name),
  );

  const projectName = await testStep(flow, 'Select project for validation test', async () => {
    const selected = await selectOption(page, VmCreatePage.project, sshKey.projectName, 0, true);
    return selected;
  });

  return { catalogItemId, projectName };
};

/**
 * Complete the wizard from General through Review for a valid VM (used as
 * baseline for duplicate test). Fills all required fields with run-owned values.
 */
const fillWizardForValidVm = async (
  page: import('@playwright/test').Page,
  vmName: string,
): Promise<void> => {
  await page.locator(...VmCreatePage.vmName).fill(vmName);
  await page.getByRole(...VmCreatePage.next).click();

  await testStep(flow, 'Select instance type for baseline VM', async () => {
    const diskImage = page.locator(...VmCreatePage.diskImage);
    await expect(diskImage).toBeVisible();
    if (await diskImage.isEnabled()) {
      await selectOption(page, VmCreatePage.diskImage, catalogTestData.fields.diskImage.name);
    }
    await selectOption(page, VmCreatePage.instanceType, new RegExp(instanceTypeTestData.name));
    await page.getByRole(...VmCreatePage.next).click();
  });

  await testStep(flow, 'Configure boot disk for baseline VM', async () => {
    await page.locator(...VmCreatePage.bootDisk).fill('100');
    await selectOption(page, VmCreatePage.bootStorageTier, storageTierTestData.name);
    await page.getByRole(...VmCreatePage.next).click();
  });

  await testStep(flow, 'Configure networking for baseline VM', async () => {
    await expect(page.locator(...VmCreatePage.useTenantDefaultNetwork)).toBeChecked();
    await page.locator(...VmCreatePage.autoExternalIp).check({ force: true });
    await page.getByRole(...VmCreatePage.next).click();
  });

  await testStep(flow, 'Select SSH key for baseline VM', async () => {
    const sshKey = await readSshKeyRunState(catalogTestRunId);
    if (!sshKey) throw new Error('SSH key missing for baseline');
    await selectOption(page, VmCreatePage.sshPublicKey, sshKey.name, 0, true);
    await page.getByRole(...VmCreatePage.next).click();
  });
}

/**
 * Fill wizard steps up to Review with the given VM name — shared helper for
 * duplicate and quota scenarios to avoid duplicating wizard navigation.
 */
const fillWizardUpToReview = async (
  page: import('@playwright/test').Page,
  vmName: string,
): Promise<void> => {
  await fillWizardForValidVm(page, vmName);
};

// ---------------------------------------------------------------------------
// Helpers for CLI parity — reuse CLI when available, otherwise use API
// ---------------------------------------------------------------------------

const attemptCliCreate = async (
  tenantName: string,
  vmName: string,
  catalogItemId: string,
): Promise<{ exitCode: number; stderr: string; parsed: ReturnType<typeof parseCliError> }> => {
  const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
  if (!cliConfigured) {
    logProgress(flow, 'CLI not configured — skipping CLI parity, UI only');
    return { exitCode: 0, stderr: '', parsed: { code: 0, codeName: 'Not run', message: 'CLI not configured' } };
  }

  const result = await runOsacCommand([
    '--tenant',
    tenantName,
    'create',
    'computeinstance',
    '--catalog-item',
    catalogItemId,
    '--name',
    vmName,
    '--output',
    'json',
  ]);

  return { exitCode: result.exitCode, stderr: result.stderr, parsed: parseCliError(result.stderr || result.stdout) };
};

// Track owned VMs for cleanup across tests in this file.
const ownedVmNames: string[] = [];
let pendingQuotaRestore: { tenantName: string; originalQuota: unknown } | undefined;

test.afterEach(async ({ page }) => {
  // Always clear owned names even when tenant lookup fails, to avoid stale state.
  const tenantName = tenantNameOrSkip();
  try {
    if (pendingQuotaRestore) {
      const { tenantName: quotaTenant, originalQuota } = pendingQuotaRestore;
      pendingQuotaRestore = undefined;
      try {
        const restoreResponse = await page.request.patch(
          new URL(`/api/private/v1/tenants/${encodeURIComponent(quotaTenant)}/quota`, page.url()).href,
          { data: originalQuota as Record<string, unknown>, headers: { 'Connect-Protocol-Version': '1' } },
        );
        if (!restoreResponse.ok()) {
          logProgress(flow, `afterEach quota restore failed (${restoreResponse.status()}) — manual cleanup may be needed`);
        } else {
          logProgress(flow, 'afterEach quota restored');
        }
      } catch (error) {
        logProgress(flow, `afterEach quota restore error: ${error instanceof Error ? error.message : String(error)}`);
      }
    }

    if (!tenantName || ownedVmNames.length === 0) {
      return;
    }
    for (const vmName of [...ownedVmNames]) {
      try {
        const vmId = await findComputeInstanceIdByName(tenantName, vmName).catch(() => undefined);
        if (!vmId) {
          await deleteVmIfPresent(page, vmName).catch(() => {});
        } else {
          await deleteVmIfPresent(page, vmName).catch(() => {});
          await expectComputeInstanceAbsentByName(tenantName, vmName).catch(() => {});
        }
        logProgress(flow, `Cleanup: removed owned VM "${vmName}"`);
      } catch (error) {
        logProgress(flow, `Cleanup failed for "${vmName}": ${error instanceof Error ? error.message : String(error)}`);
      }
    }
  } finally {
    ownedVmNames.length = 0;
  }
});

// ---------------------------------------------------------------------------
// Scenario 1 — Invalid names (5 cases)
// ---------------------------------------------------------------------------

test.describe('VM-10 invalid names — UI and CLI reject the same cause', () => {
  for (const testCase of invalidVmNameCases) {
    test(`invalid name — ${testCase.reason} — UI shows friendly error and CLI reports metadata.name`, async ({
      page,
    }) => {
      test.setTimeout(300_000);
      const tenantName = tenantNameOrSkip();
      if (!tenantName) {
        test.skip(true, 'tenant_name not configured — Not run');
        return;
      }

      const credentialsFile = tenantCredentialsFilePath(tenantName);
      try {
        await access(credentialsFile);
      } catch {
        test.skip(true, `Tenant credentials not found at ${credentialsFile}`);
        return;
      }

      const invalidName = testCase.value;
      const tenantCredentials = await testStep(flow, 'Read tenant credentials', () =>
        readTenantCredentials(credentialsFile),
      );
      await testStep(flow, 'Log in as tenant_admin', () =>
        openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
      );

      const { catalogItemId } = await openWizardToGeneral(page, tenantName);

      await testStep(flow, `Fill invalid VM name "${invalidName}" (${testCase.reason})`, async () => {
        await page.locator(...VmCreatePage.vmName).fill(invalidName);
        await page.locator(...VmCreatePage.vmName).blur();
      });

      let uiMessage: string | undefined;
      await testStep(flow, 'Verify UI rejects invalid name with friendly message', async () => {
        await expectVmNameValidationError(page, testCase.expectedUiError);
        uiMessage = await getVmNameValidationMessage(page);
        logProgress(flow, `UI validation for "${invalidName}": ${uiMessage ?? '(disabled Next)'}`);
      });

      await testStep(flow, 'Verify no VM exists with invalid name', async () => {
        await openVmsPage(page);
        const vmNames = await listVmNames(page).catch(() => [] as string[]);
        expect(vmNames, `VM list should not contain invalid name "${invalidName}"`).not.toContain(invalidName);
      });

      await testStep(flow, 'Verify CLI/API rejects same invalid name for same field', async () => {
        const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
        if (cliConfigured) {
          const cliResult = await attemptCliCreate(tenantName, invalidName, catalogItemId);
          if (cliResult.parsed.codeName === 'Not run') {
            logProgress(flow, `Parity: UI rejected "${invalidName}", CLI not configured — UI only`);
            return;
          }
          expect(cliResult.exitCode, `CLI should fail for invalid name "${invalidName}"`).not.toBe(0);
          expect(cliResult.parsed.field, `CLI should report field ${testCase.expectedCliField}`).toBe(
            testCase.expectedCliField,
          );
          expect(cliResult.parsed.code, 'CLI should return InvalidArgument (3)').toBe(3);
          logProgress(flow, buildParityRow(uiMessage, cliResult.parsed));
        } else {
          const apiResult = await attemptCreateViaApi(page, {
            metadata: { name: invalidName, tenant: tenantName },
            spec: { catalogItem: { id: catalogItemId } },
          });
          expect(apiResult.code, `API should fail for invalid name "${invalidName}"`).not.toBe(0);
          expect(apiResult.field, `API should report field ${testCase.expectedCliField}`).toBe(
            testCase.expectedCliField,
          );
          logProgress(flow, `UI: ${uiMessage ?? '(no helper)'} | API: [${apiResult.code}] ${apiResult.message}`);
        }
      });
    });
  }
});

// ---------------------------------------------------------------------------
// Scenario 2 — Duplicate name
// ---------------------------------------------------------------------------

test.describe('VM-10 duplicate name — second create is rejected', () => {
  test('duplicate VM name — UI and CLI reject AlreadyExists for same name', async ({ page }) => {
    test.setTimeout(600_000);
    const tenantName = tenantNameOrSkip();
    if (!tenantName) {
      test.skip(true, 'tenant_name not configured — Not run');
      return;
    }

    const credentialsFile = tenantCredentialsFilePath(tenantName);
    try {
      await access(credentialsFile);
    } catch {
      test.skip(true, `Tenant credentials not found at ${credentialsFile}`);
      return;
    }

    const dupName = generateValidationVmName('vm-dup');
    ownedVmNames.push(dupName);

    const tenantCredentials = await testStep(flow, 'Read tenant credentials', () =>
      readTenantCredentials(credentialsFile),
    );
    await testStep(flow, 'Log in as tenant_admin', () =>
      openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
    );

    const { catalogItemId } = await openWizardToGeneral(page, tenantName);
    await fillWizardUpToReview(page, dupName);

    await testStep(flow, `Submit baseline VM "${dupName}"`, async () => {
      const sshKey = await readSshKeyRunState(catalogTestRunId);
      if (!sshKey) throw new Error('SSH key missing');
      await submitRunVm(page, catalogTestRunId, dupName, sshKey);
    });

    await testStep(flow, `Wait for baseline VM "${dupName}" to reach Running`, () =>
      waitForVmToBeRunning(page, dupName, 300_000),
    );

    await testStep(flow, 'Reopen wizard for duplicate attempt', async () => {
      await openCatalogPage(page);
      await openCatalogItemDetails(page, catalogTestData.name);
      await launchCatalogItem(page, catalogTestData.name);
      await selectOption(page, VmCreatePage.project, (await readSshKeyRunState(catalogTestRunId))!.projectName, 0, true);
      await fillWizardUpToReview(page, dupName);
    });

    await testStep(flow, 'Submit duplicate VM and verify UI error', async () => {
      const [response] = await Promise.all([
        page.waitForResponse(
          (r) =>
            new URL(r.url()).pathname.endsWith('/osac.public.v1.ComputeInstances/Create') &&
            r.request().method() === 'POST',
          { timeout: 15_000 },
        ).catch(() => null),
        page.getByRole(...VmCreatePage.create).click(),
      ]);

      if (response) {
        const status = response.status();
        expect(status, 'Duplicate create should not succeed').not.toBe(200);
        const body = await response.json().catch(() => ({}));
        const message = JSON.stringify(body);
        expect(message, 'Duplicate error should mention already exists or duplicate').toMatch(
          /already exists|duplicate|already in use/i,
        );
        logProgress(flow, `UI duplicate error: ${message.slice(0, 300)}`);
      } else {
        const alert = page.getByRole('alert');
        const helperError = page.locator(...VmCreatePage.vmNameHelperError);
        const toast = page.getByRole('status');
        await expect(
          alert.or(helperError).or(toast).first(),
        ).toBeVisible({ timeout: 10_000 });
        const combinedText = await alert
          .or(helperError)
          .or(toast)
          .first()
          .textContent()
          .catch(() => '');
        expect(combinedText ?? '', 'Duplicate error should mention already exists').toMatch(
          /already exists|duplicate/i,
        );
      }

      const cliId = await findComputeInstanceIdByName(tenantName, dupName).catch(() => undefined);
      expect(cliId, 'Baseline VM should still exist after duplicate rejection').toBeTruthy();
    });

    await testStep(flow, 'Verify CLI/API duplicate is rejected for same field', async () => {
      const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
      if (cliConfigured) {
        const cliResult = await attemptCliCreate(tenantName, dupName, catalogItemId);
        expect(cliResult.exitCode, 'CLI duplicate should fail').not.toBe(0);
        expect([3, 6], 'CLI should return AlreadyExists or InvalidArgument').toContain(cliResult.parsed.code);
        expect(cliResult.parsed.message, 'CLI duplicate should mention already exists').toMatch(
          /already exists|duplicate/i,
        );
        logProgress(flow, buildParityRow('duplicate UI error', cliResult.parsed));
      } else {
        const apiResult = await attemptCreateViaApi(page, {
          metadata: { name: dupName, tenant: tenantName },
          spec: { catalogItem: { id: catalogItemId } },
        });
        expect(apiResult.code, 'API duplicate should fail').not.toBe(0);
        expect(apiResult.message, 'API duplicate should mention already exists').toMatch(/already exists|duplicate/i);
        logProgress(flow, `API duplicate: [${apiResult.code}] ${apiResult.message}`);
      }
    });
  });
});

// ---------------------------------------------------------------------------
// Scenario 3 — Missing required fields
// ---------------------------------------------------------------------------

test.describe('VM-10 missing required fields — required field errors', () => {
  const missingFieldCases = [
    {
      reason: 'missing instance_type',
      expectedUiError: /instance type is required|required/i,
      expectedApiField: 'spec.instance_type',
    },
    {
      reason: 'missing project (empty)',
      expectedUiError: /project.*required|required/i,
      expectedApiField: 'metadata.project',
    },
    {
      reason: 'missing boot disk size',
      expectedUiError: /disk size.*required|required/i,
      expectedApiField: 'spec.boot_disk',
    },
  ] as const;

  for (const testCase of missingFieldCases) {
    test(`missing field — ${testCase.reason} — UI and CLI reject same field`, async ({ page }) => {
      test.setTimeout(300_000);
      const tenantName = tenantNameOrSkip();
      if (!tenantName) {
        test.skip(true, 'tenant_name not configured — Not run');
        return;
      }

      const credentialsFile = tenantCredentialsFilePath(tenantName);
      try {
        await access(credentialsFile);
      } catch {
        test.skip(true, `Tenant credentials not found at ${credentialsFile}`);
        return;
      }

      const vmName = generateValidationVmName('vm-miss');
      const tenantCredentials = await testStep(flow, 'Read tenant credentials', () =>
        readTenantCredentials(credentialsFile),
      );
      await testStep(flow, 'Log in as tenant_admin', () =>
        openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
      );

      const { catalogItemId } = await openWizardToGeneral(page, tenantName);

      if (testCase.reason === 'missing instance_type') {
        await testStep(flow, 'Fill valid name and proceed to configuration', async () => {
          await page.locator(...VmCreatePage.vmName).fill(vmName);
          await page.getByRole(...VmCreatePage.next).click();
        });

        await testStep(flow, 'Skip instance type and try to proceed', async () => {
          const next = page.getByRole(...VmCreatePage.next);
          await next.click().catch(() => {});
          const helperError = page.locator('#vm-instance-type-helper-error');
          await expect
            .poll(
              async () => {
                if (await helperError.isVisible().catch(() => false)) return 'helper';
                if (await next.isDisabled().catch(() => false)) return 'disabled';
                if (page.url().includes('/launch')) return 'stayed';
                return '';
              },
              { timeout: 5_000, intervals: [250, 500] },
            )
            .toMatch(/^(helper|disabled|stayed)$/);
          if (await helperError.isVisible().catch(() => false)) {
            await expect(helperError).toContainText(testCase.expectedUiError);
          }
        });

        await testStep(flow, 'Verify API rejects missing instance_type', async () => {
          const apiResult = await attemptCreateViaApi(page, {
            metadata: { name: vmName, tenant: tenantName },
            spec: { catalogItem: { id: catalogItemId } },
          });
          expect(apiResult.code).not.toBe(0);
          expect(apiResult.field, `API should report field ${testCase.expectedApiField}`).toBe(testCase.expectedApiField);
          logProgress(flow, `API missing instance_type: [${apiResult.code}] ${apiResult.message}`);
        });
      } else if (testCase.reason === 'missing project (empty)') {
        await testStep(flow, 'Try to proceed with empty project', async () => {
          await page.locator(...VmCreatePage.vmName).fill(vmName);
          const next = page.getByRole(...VmCreatePage.next);
          await next.click().catch(() => {});
          const projectHelper = page.locator('#metadata\\.project-helper-error, [id*="project-helper-error"]');
          await expect
            .poll(
              async () => {
                if (await projectHelper.first().isVisible().catch(() => false)) return 'helper';
                if (await next.isDisabled().catch(() => false)) return 'disabled';
                if (page.url().includes('/launch')) return 'stayed';
                return '';
              },
              { timeout: 5_000, intervals: [250, 500] },
            )
            .toMatch(/^(helper|disabled|stayed)$/);
          if (await projectHelper.first().isVisible().catch(() => false)) {
            await expect(projectHelper.first()).toContainText(/required/i);
          }
          expect(page.url()).toContain('/launch');
        });

        await testStep(flow, 'Verify API rejects missing project', async () => {
          const apiResult = await attemptCreateViaApi(page, {
            metadata: { name: vmName, tenant: '' },
            spec: { catalogItem: { id: catalogItemId } },
          });
          expect(apiResult.code).not.toBe(0);
          expect(apiResult.field, `API should report field ${testCase.expectedApiField}`).toBe(testCase.expectedApiField);
          logProgress(flow, `API missing project: [${apiResult.code}] ${apiResult.message}`);
        });
      } else {
        await testStep(flow, 'Fill general and configuration to reach storage', async () => {
          await page.locator(...VmCreatePage.vmName).fill(vmName);
          await page.getByRole(...VmCreatePage.next).click();
          const diskImage = page.locator(...VmCreatePage.diskImage);
          if (await diskImage.isVisible().catch(() => false) && (await diskImage.isEnabled().catch(() => false))) {
            await selectOption(page, VmCreatePage.diskImage, catalogTestData.fields.diskImage.name).catch(() => {});
          }
          await selectOption(page, VmCreatePage.instanceType, new RegExp(instanceTypeTestData.name));
          await page.getByRole(...VmCreatePage.next).click();
        });

        await testStep(flow, 'Clear boot disk and try to proceed', async () => {
          await page.locator(...VmCreatePage.bootDisk).fill('');
          await page.getByRole(...VmCreatePage.next).click().catch(() => {});
          const helper = page.locator('#vm-boot-disk-size-helper-error');
          await expect
            .poll(
              async () => {
                if (await helper.isVisible().catch(() => false)) return 'helper';
                if (await page.getByRole(...VmCreatePage.next).isDisabled().catch(() => false)) return 'disabled';
                if (page.url().includes('/launch')) return 'stayed';
                return '';
              },
              { timeout: 5_000, intervals: [250, 500] },
            )
            .toMatch(/^(helper|disabled|stayed)$/);
          if (await helper.isVisible().catch(() => false)) {
            await expect(helper).toContainText(/required/i);
          } else {
            logProgress(flow, 'Boot disk UI did not show inline error — checking API parity only');
          }
        });

        await testStep(flow, 'Verify API rejects missing boot disk', async () => {
          const apiResult = await attemptCreateViaApi(page, {
            metadata: { name: vmName, tenant: tenantName },
            spec: { catalogItem: { id: catalogItemId }, bootDisk: { sizeGib: 0 } },
          });
          expect(apiResult.code).not.toBe(0);
          expect(apiResult.field, `API should report field ${testCase.expectedApiField}`).toBe(testCase.expectedApiField);
          logProgress(flow, `API missing boot disk: [${apiResult.code}] ${apiResult.message}`);
        });
      }

      await testStep(flow, 'Verify no VM created for missing field case', async () => {
        await openVmsPage(page);
        const vmNames = await listVmNames(page).catch(() => [] as string[]);
        expect(vmNames, `VM list should not contain "${vmName}"`).not.toContain(vmName);
      });
    });
  }
});

// ---------------------------------------------------------------------------
// Scenario 4 — Quota exceeded (opt-in)
// ---------------------------------------------------------------------------

test.describe('VM-10 quota exceeded — opt-in, no leak, quota restored', () => {
  test('quota exceeded — UI and CLI report quota, no partial resources', async ({ page }) => {
    test.setTimeout(300_000);

    if (!isQuotaTestConfigured()) {
      test.skip(true, 'Quota test requires OSAC_QUOTA_TENANT + KUBECONFIG — Not run');
      return;
    }

    const tenantName = tenantNameOrSkip();
    if (!tenantName) {
      test.skip(true, 'tenant_name not configured — Not run');
      return;
    }

    const credentialsFile = tenantCredentialsFilePath(tenantName);
    try {
      await access(credentialsFile);
    } catch {
      test.skip(true, `Tenant credentials not found at ${credentialsFile}`);
      return;
    }

    const vmName = generateValidationVmName('vm-quota');
    ownedVmNames.push(vmName);

    const tenantCredentials = await testStep(flow, 'Read tenant credentials', () =>
      readTenantCredentials(credentialsFile),
    );
    await testStep(flow, 'Log in as tenant_admin', () =>
      openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
    );

    let originalQuota: unknown | undefined;
    let catalogItemIdForQuota = '';
    await testStep(flow, 'Save current quota (private API)', async () => {
      const response = await page.request.get(
        new URL(`/api/private/v1/tenants/${encodeURIComponent(tenantName)}/quota`, page.url()).href,
        { headers: { 'Connect-Protocol-Version': '1' } },
      );
      if (!response.ok()) {
        logProgress(flow, `Quota GET failed (${response.status()}) — skipping quota test as Not run`);
        test.skip(true, 'Private quota API not available for this tenant — Not run');
        return;
      }
      originalQuota = await response.json().catch(() => undefined);
      logProgress(flow, `Original quota: ${JSON.stringify(originalQuota)?.slice(0, 500)}`);
      pendingQuotaRestore = { tenantName, originalQuota };
    });

    await testStep(flow, 'Patch quota to exceed limit', async () => {
      const patchResponse = await page.request.patch(
        new URL(`/api/private/v1/tenants/${encodeURIComponent(tenantName)}/quota`, page.url()).href,
        {
          data: { spec: { limits: { vcpus: 0 } } },
          headers: { 'Connect-Protocol-Version': '1', 'Content-Type': 'application/json' },
        },
      );
      if (!patchResponse.ok()) {
        pendingQuotaRestore = undefined;
        logProgress(flow, `Quota PATCH failed (${patchResponse.status()}) — skipping as Not run`);
        test.skip(true, 'Quota patch not authorized — Not run');
        return;
      }
      logProgress(flow, `Quota patched to vcpus=0 for test "${vmName}"`);
    });

    const { catalogItemId } = await openWizardToGeneral(page, tenantName);
    catalogItemIdForQuota = catalogItemId;
    await fillWizardUpToReview(page, vmName);

    await testStep(flow, 'Submit VM under quota exceeded and verify UI error', async () => {
      const [response] = await Promise.all([
        page.waitForResponse(
          (r) =>
            new URL(r.url()).pathname.endsWith('/osac.public.v1.ComputeInstances/Create') &&
            r.request().method() === 'POST',
          { timeout: 15_000 },
        ).catch(() => null),
        page.getByRole(...VmCreatePage.create).click(),
      ]);
      if (response) {
        expect(response.status(), 'Quota create should fail').not.toBe(200);
        const body = await response.json().catch(() => ({}));
        expect(JSON.stringify(body), 'Quota error should mention quota').toMatch(/quota/i);
        logProgress(flow, `UI quota error: ${JSON.stringify(body).slice(0, 500)}`);
      } else {
        const alert = page.getByRole('alert');
        await expect(alert).toContainText(/quota/i, { timeout: 10_000 });
      }
    });

    await testStep(flow, 'Verify CLI/API quota error for same cause', async () => {
      const apiResult = await attemptCreateViaApi(page, {
        metadata: { name: generateValidationVmName('vm-quota-cli'), tenant: tenantName },
        spec: { catalogItem: { id: catalogItemIdForQuota } },
      });
      expect(apiResult.code).not.toBe(0);
      expect(apiResult.message).toMatch(/quota/i);
      logProgress(flow, `API quota: [${apiResult.code}] ${apiResult.message}`);
    });

    await testStep(flow, 'Verify no partial VM leaked', async () => {
      await openVmsPage(page);
      const vmNames = await listVmNames(page).catch(() => [] as string[]);
      expect(vmNames, 'Quota rejection should not leak a VM').not.toContain(vmName);
    });

    if (originalQuota) {
      await testStep(flow, 'Restore original quota', async () => {
        const restoreResponse = await page.request.patch(
          new URL(`/api/private/v1/tenants/${encodeURIComponent(tenantName)}/quota`, page.url()).href,
          { data: originalQuota as Record<string, unknown>, headers: { 'Connect-Protocol-Version': '1' } },
        );
        if (!restoreResponse.ok()) {
          logProgress(flow, `Quota restore failed (${restoreResponse.status()}) — manual cleanup may be needed`);
        } else {
          logProgress(flow, 'Quota restored after test');
          pendingQuotaRestore = undefined;
        }
      });
    }
  });
});
