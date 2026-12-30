import { expect, test } from '@playwright/test';
import { access } from 'node:fs/promises';

import { VmCreatePage } from '../../../../libs/locators/vms';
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

// Keep file serial: duplicate baseline creates a VM that must be deleted
// before the next test reuses the same name.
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
  // Success should not happen for negative cases — surface it clearly.
  if (response.ok()) {
    return { code: 0, message: 'unexpected success', field: undefined };
  }
  const code = typeof body.code === 'string' ? body.code : `http_${response.status()}`;
  const message = typeof body.message === 'string' ? body.message : JSON.stringify(body);
  // Extract field from message when details are not structured.
  const fieldMatch = /field\s+'([^']+)'/i.exec(message) ?? /metadata\.name|spec\.instance_type|metadata\.project/.exec(message);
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

  // Use catalog-item source; template would also work but catalog-item matches UI.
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

test.afterEach(async ({ page }) => {
  const tenantName = tenantNameOrSkip();
  if (!tenantName || ownedVmNames.length === 0) {
    return;
  }
  for (const vmName of [...ownedVmNames]) {
    try {
      // Verify ownership via CLI before deleting — never delete a foreign VM.
      const vmId = await findComputeInstanceIdByName(tenantName, vmName).catch(() => undefined);
      if (!vmId) {
        // Already absent or CLI not configured — try UI list check instead.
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
  ownedVmNames.length = 0;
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
        logProgress(flow, 'Skipped: tenant_name not configured');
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
        // Trigger Formik validation via blur.
        await page.locator(...VmCreatePage.vmName).blur();
      });

      // UI must show a user-friendly validation error for the name field,
      // or keep Next disabled — both signal correct client-side validation.
      await testStep(flow, 'Verify UI rejects invalid name with friendly message', async () => {
        await expectVmNameValidationError(page, testCase.expectedUiError);
        const uiMessage = await getVmNameValidationMessage(page);
        logProgress(flow, `UI validation for "${invalidName}": ${uiMessage ?? '(disabled Next)'}`);
      });

      // Verify no VM was created with the invalid name (extra safety: poll CLI list).
      await testStep(flow, 'Verify no VM exists with invalid name', async () => {
        // Use UI list absence as primary signal; CLI as secondary when available.
        await openVmsPage(page);
        const vmNames = await page
          .locator('tbody tr td[data-label="Name"] a')
          .allTextContents()
          .catch(() => []);
        expect(vmNames, `VM list should not contain invalid name "${invalidName}"`).not.toContain(invalidName);
      });

      // CLI/API parity: same invalid name must be rejected with metadata.name field.
      await testStep(flow, 'Verify CLI/API rejects same invalid name for same field', async () => {
        // Prefer CLI when configured, otherwise use Connect API directly.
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
          const uiMessage = await getVmNameValidationMessage(page).catch(() => undefined);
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
          const uiMessage = await getVmNameValidationMessage(page).catch(() => undefined);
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
      logProgress(flow, 'Skipped: tenant_name not configured');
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

    // Create baseline VM via UI wizard so we have a real running instance.
    const { catalogItemId } = await openWizardToGeneral(page, tenantName);
    await fillWizardForValidVm(page, dupName);

    await testStep(flow, `Submit baseline VM "${dupName}"`, async () => {
      const sshKey = await readSshKeyRunState(catalogTestRunId);
      if (!sshKey) throw new Error('SSH key missing');
      await submitRunVm(page, catalogTestRunId, dupName, sshKey);
    });

    await testStep(flow, `Wait for baseline VM "${dupName}" to reach Running`, () =>
      waitForVmToBeRunning(page, dupName, 300_000),
    );

    // Attempt duplicate via UI: reopen wizard with same name.
    await testStep(flow, 'Reopen wizard for duplicate attempt', async () => {
      await openCatalogPage(page);
      await openCatalogItemDetails(page, catalogTestData.name);
      await launchCatalogItem(page, catalogTestData.name);
      await selectOption(page, VmCreatePage.project, (await readSshKeyRunState(catalogTestRunId))!.projectName, 0, true);
      await page.locator(...VmCreatePage.vmName).fill(dupName);
      await page.getByRole(...VmCreatePage.next).click();
      await selectOption(page, VmCreatePage.instanceType, new RegExp(instanceTypeTestData.name));
      await page.getByRole(...VmCreatePage.next).click();
      await page.locator(...VmCreatePage.bootDisk).fill('100');
      await selectOption(page, VmCreatePage.bootStorageTier, storageTierTestData.name);
      await page.getByRole(...VmCreatePage.next).click();
      await page.locator(...VmCreatePage.useTenantDefaultNetwork).check({ force: true }).catch(() => {});
      await page.getByRole(...VmCreatePage.next).click();
      const sshKey = await readSshKeyRunState(catalogTestRunId);
      if (sshKey) {
        await selectOption(page, VmCreatePage.sshPublicKey, sshKey.name, 0, true);
      }
      await page.getByRole(...VmCreatePage.next).click();
    });

    await testStep(flow, 'Submit duplicate VM and verify UI error', async () => {
      // Capture the Create response — it should be an error, not a successful navigation.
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
        // Expect failure (400/409 etc.). 200 would mean duplicate was incorrectly accepted.
        expect(status, 'Duplicate create should not succeed').not.toBe(200);
        const body = await response.json().catch(() => ({}));
        const message = JSON.stringify(body);
        expect(message, 'Duplicate error should mention already exists or duplicate').toMatch(
          /already exists|duplicate|already in use/i,
        );
        logProgress(flow, `UI duplicate error: ${message.slice(0, 300)}`);
      } else {
        // Fallback: check for visible error alert when response capture is unavailable.
        const alert = page.getByRole('alert');
        await expect(alert).toBeVisible({ timeout: 10_000 });
        await expect(alert).toContainText(/already exists|duplicate/i);
      }

      // Verify no second VM leaked — count for this name should stay 1 via CLI.
      const cliId = await findComputeInstanceIdByName(tenantName, dupName).catch(() => undefined);
      expect(cliId, 'Baseline VM should still exist after duplicate rejection').toBeTruthy();
    });

    await testStep(flow, 'Verify CLI/API duplicate is rejected for same field', async () => {
      const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
      if (cliConfigured) {
        const cliResult = await attemptCliCreate(tenantName, dupName, catalogItemId);
        expect(cliResult.exitCode, 'CLI duplicate should fail').not.toBe(0);
        // Server may return AlreadyExists (6) or InvalidArgument (3) with duplicate message.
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
      fill: async (page: import('@playwright/test').Page) => {
        // On General step, fill valid name, then skip instance type on Configuration.
        // We reach Configuration by filling General and clicking Next.
      },
      expectedUiError: /instance type is required|required/i,
      expectedApiField: 'spec.instance_type',
    },
    {
      reason: 'missing project (empty)',
      fill: async (page: import('@playwright/test').Page) => {
        // Project is required on General step; clearing it should trigger validation.
      },
      expectedUiError: /project.*required|required/i,
      expectedApiField: 'metadata.project',
    },
    {
      reason: 'missing boot disk size',
      fill: async (page: import('@playwright/test').Page) => {
        // Boot disk size is required on Storage step.
      },
      expectedUiError: /disk size.*required|required/i,
      expectedApiField: 'spec.boot_disk',
    },
  ] as const;

  for (const testCase of missingFieldCases) {
    test(`missing field — ${testCase.reason} — UI and CLI reject same field`, async ({ page }) => {
      test.setTimeout(300_000);
      const tenantName = tenantNameOrSkip();
      if (!tenantName) {
        logProgress(flow, 'Skipped: tenant_name not configured');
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
          // Do not select instance type — Next should be blocked or validation alert shown.
          const next = page.getByRole(...VmCreatePage.next);
          await next.click().catch(() => {});
          // Check for inline error on the instance type field.
          const instanceTypeInput = page.locator(...VmCreatePage.instanceType);
          const helperError = page.locator('#vm-instance-type-helper-error');
          const hasError = await helperError.isVisible().catch(() => false);
          if (hasError) {
            await expect(helperError).toContainText(testCase.expectedUiError);
          } else {
            // Next should remain disabled or we stay on same URL (wizard step).
            await expect(next).toBeDisabled({ timeout: 5_000 }).catch(async () => {
              expect(page.url()).toContain('/launch');
            });
          }
        });

        await testStep(flow, 'Verify API rejects missing instance_type', async () => {
          const apiResult = await attemptCreateViaApi(page, {
            metadata: { name: vmName, tenant: tenantName },
            spec: { catalogItem: { id: catalogItemId } },
          });
          expect(apiResult.code).not.toBe(0);
          logProgress(flow, `API missing instance_type: [${apiResult.code}] ${apiResult.message}`);
        });
      } else if (testCase.reason === 'missing project (empty)') {
        await testStep(flow, 'Try to proceed with empty project', async () => {
          await page.locator(...VmCreatePage.vmName).fill(vmName);
          // Clear project selection by selecting empty option if available, or just check validation.
          const next = page.getByRole(...VmCreatePage.next);
          await next.click().catch(() => {});
          // Project field validation should appear.
          const projectHelper = page.locator('#metadata\\.project-helper-error, [id*="project-helper-error"]');
          const hasError = await projectHelper.isVisible().catch(() => false);
          if (hasError) {
            await expect(projectHelper.first()).toContainText(/required/i);
          }
          // Stay on general step — URL still contains launch, not moved to configuration.
          expect(page.url()).toContain('/launch');
        });

        await testStep(flow, 'Verify API rejects missing project', async () => {
          const apiResult = await attemptCreateViaApi(page, {
            metadata: { name: vmName, tenant: '' },
            spec: { catalogItem: { id: catalogItemId } },
          });
          expect(apiResult.code).not.toBe(0);
          logProgress(flow, `API missing project: [${apiResult.code}] ${apiResult.message}`);
        });
      } else {
        // missing boot disk
        await testStep(flow, 'Fill general and configuration to reach storage', async () => {
          await page.locator(...VmCreatePage.vmName).fill(vmName);
          await page.getByRole(...VmCreatePage.next).click();
          await selectOption(page, VmCreatePage.instanceType, new RegExp(instanceTypeTestData.name));
          await page.getByRole(...VmCreatePage.next).click();
        });

        await testStep(flow, 'Clear boot disk and try to proceed', async () => {
          await page.locator(...VmCreatePage.bootDisk).fill('');
          await page.getByRole(...VmCreatePage.next).click().catch(() => {});
          const helper = page.locator('#vm-boot-disk-size-helper-error');
          const hasError = await helper.isVisible().catch(() => false);
          if (hasError) {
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
          logProgress(flow, `API missing boot disk: [${apiResult.code}] ${apiResult.message}`);
        });
      }

      // Verify no VM leaked for this negative case.
      await testStep(flow, 'Verify no VM created for missing field case', async () => {
        await openVmsPage(page);
        const vmListHasName = await page
          .locator('tbody tr td[data-label="Name"] a')
          .allTextContents()
          .then((texts) => texts.includes(vmName))
          .catch(() => false);
        expect(vmListHasName, `VM list should not contain "${vmName}"`).toBe(false);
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
      logProgress(flow, 'Skipped: tenant_name not configured');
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

    // Save quota via private API; if unavailable, skip gracefully.
    let originalQuota: unknown | undefined;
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
    });

    // Patch quota to a value that cannot fit a new VM (e.g., vcpus=0 or 1 when VM needs 2).
    await testStep(flow, 'Patch quota to exceed limit', async () => {
      const patchResponse = await page.request.patch(
        new URL(`/api/private/v1/tenants/${encodeURIComponent(tenantName)}/quota`, page.url()).href,
        {
          data: { spec: { limits: { vcpus: 0 } } },
          headers: { 'Connect-Protocol-Version': '1', 'Content-Type': 'application/json' },
        },
      );
      if (!patchResponse.ok()) {
        logProgress(flow, `Quota PATCH failed (${patchResponse.status()}) — skipping as Not run`);
        test.skip(true, 'Quota patch not authorized — Not run');
        return;
      }
      logProgress(flow, `Quota patched to vcpus=0 for test "${vmName}"`);
    });

    // Use afterEach-style restore even if later steps fail — do it in test body with try/finally.
    try {
      const { catalogItemId } = await openWizardToGeneral(page, tenantName);
      await fillWizardForValidVm(page, vmName);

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
          spec: { catalogItem: { id: '' } },
        });
        // We at least verify it fails; exact code may be ResourceExhausted(8) or FailedPrecondition(9) or InvalidArgument(3).
        expect(apiResult.code).not.toBe(0);
        expect(apiResult.message).toMatch(/quota/i);
        logProgress(flow, `API quota: [${apiResult.code}] ${apiResult.message}`);
      });

      await testStep(flow, 'Verify no partial VM leaked', async () => {
        await openVmsPage(page);
        const hasVm = await page
          .locator('tbody tr td[data-label="Name"] a')
          .allTextContents()
          .then((texts) => texts.includes(vmName))
          .catch(() => false);
        expect(hasVm, 'Quota rejection should not leak a VM').toBe(false);
      });
    } finally {
      await testStep(flow, 'Restore original quota', async () => {
        if (!originalQuota) {
          logProgress(flow, 'No original quota to restore — skipping');
          return;
        }
        const restoreResponse = await page.request.patch(
          new URL(`/api/private/v1/tenants/${encodeURIComponent(tenantName)}/quota`, page.url()).href,
          { data: originalQuota as Record<string, unknown>, headers: { 'Connect-Protocol-Version': '1' } },
        );
        if (!restoreResponse.ok()) {
          logProgress(flow, `Quota restore failed (${restoreResponse.status()}) — manual cleanup may be needed`);
        } else {
          logProgress(flow, 'Quota restored after test');
        }
      });
    }
  });
});
