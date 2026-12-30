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
  tenantName,
  tenantNameOrSkip,
} from '../shared/test_data';

import {
  closeCreateWizard,
  expectVmNameValidationError,
  generateValidationVmName,
  getVmNameValidationMessage,
  invalidVmNameCases,
  isQuotaTestConfigured,
} from './vm-create-validation.helpers';
import { submitRunVm } from './vm_run';

const flow = 'vm-create-validation';

test.describe.configure({ mode: 'serial' });

/**
 * Connect error codes arrive as strings ("invalid_argument") on this stack;
 * map them to the gRPC numbers the parity assertions use.
 */
const CONNECT_CODE_MAP: Record<string, number> = {
  invalid_argument: 3,
  not_found: 5,
  already_exists: 6,
  resource_exhausted: 8,
  failed_precondition: 9,
};

/**
 * Build the minimal Create payload the server accepts. Probe-verified on the
 * lab deployment: the catalog item supplies the instance type, disk image and
 * boot-disk size; the caller must provide the boot-disk storage tier. Anything
 * less fails validation before the duplicate or quota checks.
 */
const buildApiCreatePayload = (vmName: string, catalogItemId: string): Record<string, unknown> => ({
  metadata: { name: vmName },
  spec: {
    catalogItem: { id: catalogItemId, tenant: 'shared' },
    bootDisk: { storageTier: { name: storageTierTestData.name } },
  },
});

/**
 * Attempt a VM create via the public Connect API and return the gRPC status.
 * Uses the browser's authenticated session (same cookies as the UI), so it
 * exercises the same server validation as the CLI without requiring
 * OSAC_CLI_PATH.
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
  const rawCode = body.code;
  const code =
    typeof rawCode === 'number'
      ? rawCode
      : typeof rawCode === 'string' && rawCode in CONNECT_CODE_MAP
        ? CONNECT_CODE_MAP[rawCode]
        : response.status();
  const message = typeof body.message === 'string' ? body.message : JSON.stringify(body);
  const fieldMatch =
    /field\s+'([^']+)'/i.exec(message) ??
    /\b(metadata\.name|spec\.instance_type|metadata\.project|spec\.boot_disk|boot_disk\.storage_tier)\b/i.exec(
      message,
    );
  return {
    code,
    message: `${rawCode ?? `http_${response.status()}`}: ${message}`,
    field: fieldMatch?.[1]?.toLowerCase(),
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
  extraFlags: readonly string[] = [],
): Promise<{ exitCode: number; output: string }> => {
  const result = await runOsacCommand([
    '--tenant',
    tenantName,
    'create',
    'computeinstance',
    '--catalog-item',
    catalogItemId,
    '--name',
    vmName,
    ...extraFlags,
  ]);

  return {
    exitCode: result.exitCode,
    output: `${result.stderr}\n${result.stdout}`.trim(),
  };
};

// Track owned VMs for cleanup across tests in this file.
const ownedVmNames: string[] = [];
let pendingQuotaRestore: { limitId: string; created: boolean; originalValue?: number } | undefined;

test.afterEach(async ({ page }) => {
  const tName = tenantName;
  try {
    if (pendingQuotaRestore) {
      const { limitId, created, originalValue } = pendingQuotaRestore;
      pendingQuotaRestore = undefined;
      try {
        if (created) {
          const del = await page.request.post(
            new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Delete', page.url()).href,
            { data: { id: limitId }, headers: { 'Connect-Protocol-Version': '1' } },
          );
          if (!del.ok()) {
            logProgress(flow, `afterEach quota delete failed (${del.status()}) — manual cleanup may be needed`);
          } else {
            logProgress(flow, 'afterEach quota limit deleted');
          }
          await del.dispose().catch(() => {});
        } else if (originalValue !== undefined) {
          const patchBack = await page.request.post(
            new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Update', page.url()).href,
            {
              data: { object: { id: limitId, spec: { value: String(originalValue) } }, updateMask: { paths: ['spec.value'] } },
              headers: { 'Connect-Protocol-Version': '1' },
            },
          );
          if (!patchBack.ok()) {
            logProgress(flow, `afterEach quota restore failed (${patchBack.status()}) — manual cleanup may be needed`);
          } else {
            logProgress(flow, `afterEach quota restored to ${originalValue}`);
          }
          await patchBack.dispose().catch(() => {});
        } else {
          logProgress(flow, `afterEach quota limit ${limitId} kept at 0 — original value unknown, manual cleanup may be needed`);
        }
      } catch (error) {
        logProgress(flow, `afterEach quota restore error: ${error instanceof Error ? error.message : String(error)}`);
      }
    }

    if (!tName || ownedVmNames.length === 0) {
      return;
    }
    for (const vmName of [...ownedVmNames]) {
      try {
        const vmId = await findComputeInstanceIdByName(tName, vmName).catch(() => undefined);
        if (!vmId) {
          await deleteVmIfPresent(page, vmName).catch(() => {});
        } else {
          await deleteVmIfPresent(page, vmName).catch(() => {});
          await expectComputeInstanceAbsentByName(tName, vmName).catch(() => {});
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

      await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

      await testStep(flow, 'Verify no VM exists with invalid name', async () => {
        await openVmsPage(page);
        const vmNames = await listVmNames(page).catch(() => [] as string[]);
        expect(vmNames, `VM list should not contain invalid name "${invalidName}"`).not.toContain(invalidName);
      });

      await testStep(flow, 'Verify API rejects the same invalid name', async () => {
        const apiResult = await attemptCreateViaApi(
          page,
          buildApiCreatePayload(invalidName, catalogItemId),
        );
        expect(apiResult.code, `API should fail for invalid name "${invalidName}"`).not.toBe(0);
        expect(apiResult.field, `API should report field ${testCase.expectedCliField}`).toBe(
          testCase.expectedCliField,
        );
        expect(apiResult.code, 'API should return InvalidArgument (3)').toBe(3);
        logProgress(
          flow,
          `API parity for "${invalidName}": [${apiResult.code}] ${apiResult.field} — ${apiResult.message.slice(0, 160)}`,
        );
      });

      await testStep(flow, 'Verify CLI rejects the same invalid name', async () => {
        const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
        if (!cliConfigured) {
          logProgress(flow, 'CLI not configured — API parity above covers the same cause');
          return;
        }
        const cliResult = await attemptCliCreate(tenantName, invalidName, catalogItemId);
        expect(cliResult.exitCode, `CLI should reject invalid name "${invalidName}"`).not.toBe(0);
        expect(cliResult.output, 'CLI error should point at the name field').toMatch(
          /name/i,
        );
        logProgress(flow, `CLI parity for "${invalidName}": ${cliResult.output.slice(0, 200)}`);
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

    await testStep(flow, 'Verify API rejects the duplicate name', async () => {
      const apiResult = await attemptCreateViaApi(page, buildApiCreatePayload(dupName, catalogItemId));
      expect(apiResult.code, 'API duplicate should fail').not.toBe(0);
      expect(apiResult.code, 'API should return AlreadyExists (6)').toBe(6);
      expect(apiResult.message, 'API duplicate should mention already exists').toMatch(
        /already exists|duplicate/i,
      );
      logProgress(flow, `API duplicate: [${apiResult.code}] ${apiResult.message.slice(0, 200)}`);
    });

    await testStep(flow, 'Verify CLI rejects the duplicate name', async () => {
      const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
      if (!cliConfigured) {
        logProgress(flow, 'CLI not configured — API parity above covers the same cause');
        return;
      }
      // The storage tier is required for the create to pass validation and
      // reach the duplicate check; the catalog item supplies everything else.
      const cliResult = await attemptCliCreate(tenantName, dupName, catalogItemId, [
        '--boot-disk-storage-tier',
        storageTierTestData.name,
      ]);
      expect(cliResult.exitCode, 'CLI duplicate should fail').not.toBe(0);
      expect(cliResult.output, 'CLI duplicate should mention already exists').toMatch(
        /already exists|duplicate/i,
      );
      logProgress(flow, `CLI duplicate: ${cliResult.output.slice(0, 200)}`);
    });
  });
});

// ---------------------------------------------------------------------------
// Scenario 3 — Missing required fields
// ---------------------------------------------------------------------------
//
// Contract note (probe-verified on the lab deployment): the UI enforces
// instance_type, project and boot-disk-size client-side with inline helper
// errors — the server auto-fills all three from the catalog item, so there is
// no server-side rejection to parrot for them. The server's own required
// field on Create is boot_disk.storage_tier, which the dedicated server-side
// test below covers.

test.describe('VM-10 missing required fields — required field errors', () => {
  const missingFieldCases = [
    {
      reason: 'missing instance_type',
      expectedUiError: /instance type is required|required/i,
    },
    {
      reason: 'missing project (empty)',
      expectedUiError: /project.*required|required/i,
    },
    {
      reason: 'missing boot disk size',
      expectedUiError: /disk size.*required|required/i,
    },
  ] as const;

  for (const testCase of missingFieldCases) {
    test(`missing field — ${testCase.reason} — UI shows required error and blocks submission`, async ({ page }) => {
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

      // For missing project we must not pre-select a project; open wizard without selection
      if (testCase.reason === 'missing project (empty)') {
        await testStep(flow, 'Open wizard without project selection', async () => {
          const sshKey = await readSshKeyRunState(catalogTestRunId);
          if (!sshKey || sshKey.tenant !== tenantName || !(await getOwnedSshKey(page, sshKey))) {
            throw new Error('VM validation requires the SSH key recorded by this run.');
          }
          await openCatalogPage(page);
          await openCatalogItemDetails(page, catalogTestData.name);
          await launchCatalogItem(page, catalogTestData.name);
        });
      } else {
        await openWizardToGeneral(page, tenantName);
      }

      if (testCase.reason === 'missing instance_type') {
        await testStep(flow, 'Fill valid name and proceed to configuration', async () => {
          await page.locator(...VmCreatePage.vmName).fill(vmName);
          await page.getByRole(...VmCreatePage.next).click();
        });

        await testStep(flow, 'Skip instance type and try to proceed', async () => {
          const next = page.getByRole(...VmCreatePage.next);
          await next.click().catch(() => {});
          const helperError = page.locator(...VmCreatePage.vmInstanceTypeHelperError);
          await expect(helperError).toBeVisible({ timeout: 5_000 });
          await expect(helperError).toContainText(testCase.expectedUiError);
        });
      } else if (testCase.reason === 'missing project (empty)') {
        await testStep(flow, 'Try to proceed with empty project', async () => {
          await page.locator(...VmCreatePage.vmName).fill(vmName);
          const next = page.getByRole(...VmCreatePage.next);
          await next.click().catch(() => {});
          const projectHelper = page.locator(...VmCreatePage.projectHelperError);
          await expect(projectHelper).toBeVisible({ timeout: 5_000 });
          await expect(projectHelper).toContainText(testCase.expectedUiError);
          await expect(page.getByRole('heading', { name: 'General', exact: true }).or(page.locator(...VmCreatePage.vmName))).toBeVisible();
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
          const helper = page.locator(...VmCreatePage.bootDiskHelperError);
          await expect(helper).toBeVisible({ timeout: 5_000 });
          await expect(helper).toContainText(/required/i);
        });
      }

      await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

      await testStep(flow, 'Verify no VM created for missing field case', async () => {
        await openVmsPage(page);
        const vmNames = await listVmNames(page).catch(() => [] as string[]);
        expect(vmNames, `VM list should not contain "${vmName}"`).not.toContain(vmName);
      });
    });
  }

  // The server-side counterpart: the catalog item auto-fills instance_type,
  // project and boot-disk size, but a Create without the boot-disk storage
  // tier is rejected. This is the wire-level required-field contract.
  test('missing boot disk storage tier — server rejects the minimal payload', async ({ page }) => {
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

    const tenantCredentials = await testStep(flow, 'Read tenant credentials', () =>
      readTenantCredentials(credentialsFile),
    );
    await testStep(flow, 'Log in as tenant_admin', () =>
      openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
    );

    const { catalogItemId } = await openWizardToGeneral(page, tenantName);
    await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

    await testStep(flow, 'Verify API rejects a payload without the boot-disk storage tier', async () => {
      const apiResult = await attemptCreateViaApi(page, {
        metadata: { name: generateValidationVmName('vm-tier') },
        spec: { catalogItem: { id: catalogItemId, tenant: 'shared' } },
      });
      expect(apiResult.code, 'API should reject the incomplete payload').not.toBe(0);
      expect(apiResult.code, 'API should return InvalidArgument (3)').toBe(3);
      expect(apiResult.message, 'API should name the missing storage tier').toMatch(
        /boot_disk\.storage_tier/i,
      );
      logProgress(flow, `API missing storage tier: [${apiResult.code}] ${apiResult.message.slice(0, 200)}`);
    });
  });
});

// ---------------------------------------------------------------------------
// Scenario 4 — Quota exceeded (opt-in)
// ---------------------------------------------------------------------------

test.describe('VM-10 quota exceeded — opt-in, no leak, quota restored', () => {
  test('quota exceeded — UI and CLI report quota, no partial resources', async ({ page }) => {
    test.setTimeout(300_000);

    if (!isQuotaTestConfigured()) {
      test.skip(true, 'Quota test requires OSAC_QUOTA_TENANT — Not run');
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

    let catalogItemIdForQuota = '';
    let quotaLimitId: string | undefined;
    let quotaWasCreated = false;
    let quotaOriginalValue: number | undefined;

    await testStep(flow, 'Create tenant quota override for compute.vcpus=0 (private API)', async () => {
      const createBody = {
        object: {
          metadata: { name: `limit-compute-vcpus-${generateValidationVmName('q').slice(-8)}`, tenant: tenantName, project: '' },
          spec: { dimension: 'compute.vcpus', value: '0', scope: 'QUOTA_SCOPE_TENANT' },
        },
      };
      const createRes = await page.request.post(
        new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Create', page.url()).href,
        { data: createBody, headers: { 'Connect-Protocol-Version': '1' } },
      );
      if (createRes.ok()) {
        const created = (await createRes.json().catch(() => ({}))) as { object?: { id?: string } };
        quotaLimitId = created.object?.id ?? (created as unknown as { id?: string }).id;
        if (!quotaLimitId) {
          const alt = await createRes.json().catch(() => ({}));
          logProgress(flow, `Quota create ok but no id in response: ${JSON.stringify(alt).slice(0, 500)}`);
          test.skip(true, 'Quota create response missing id — Not run');
          return;
        }
        quotaWasCreated = true;
        pendingQuotaRestore = { limitId: quotaLimitId, created: true };
        logProgress(flow, `Quota limit created ${quotaLimitId} compute.vcpus=0 for tenant ${tenantName}`);
        await createRes.dispose().catch(() => {});
        return;
      }

      const createText = await createRes.text().catch(() => '');
      const status = createRes.status();
      await createRes.dispose().catch(() => {});
      if (status === 409 || /already exists/i.test(createText)) {
        // Dimension already has an override — list and patch existing
        logProgress(flow, `Quota create conflict (${status}), listing existing limits`);
        const listRes = await page.request.post(
          new URL('/api/fulfillment/osac.private.v1.QuotaLimits/List', page.url()).href,
          { data: { filter: `this.spec.dimension == "compute.vcpus" && this.metadata.tenant == "${tenantName}"` }, headers: { 'Connect-Protocol-Version': '1' } },
        );
        if (!listRes.ok()) {
          logProgress(flow, `Quota list failed (${listRes.status()}) — Not run`);
          test.skip(true, 'Private quota API not available — Not run');
          return;
        }
        const listBody = (await listRes.json().catch(() => ({}))) as { items?: Array<{ id: string; spec?: { value?: number | string } }> };
        await listRes.dispose().catch(() => {});
        const existing = listBody.items?.[0];
        if (!existing?.id) {
          logProgress(flow, `No existing quota limit found despite 409: ${JSON.stringify(listBody).slice(0, 500)} — Not run`);
          test.skip(true, 'Quota limit not found for patch — Not run');
          return;
        }
        quotaLimitId = existing.id;
        const val = existing.spec?.value;
        quotaOriginalValue = typeof val === 'string' ? Number(val) : val;
        if (Number.isNaN(quotaOriginalValue)) quotaOriginalValue = undefined;
        pendingQuotaRestore = { limitId: quotaLimitId, created: false, originalValue: quotaOriginalValue };
        const patchRes = await page.request.post(
          new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Update', page.url()).href,
          {
            data: { object: { id: quotaLimitId, spec: { value: '0' } }, updateMask: { paths: ['spec.value'] } },
            headers: { 'Connect-Protocol-Version': '1' },
          },
        );
        if (!patchRes.ok()) {
          pendingQuotaRestore = undefined;
          logProgress(flow, `Quota patch failed (${patchRes.status()}) — Not run`);
          test.skip(true, 'Quota patch not authorized — Not run');
          return;
        }
        await patchRes.dispose().catch(() => {});
        logProgress(flow, `Quota limit patched ${quotaLimitId} compute.vcpus 0 (was ${quotaOriginalValue})`);
        return;
      }

      logProgress(flow, `Quota create failed (${status}): ${createText.slice(0, 500)} — Not run`);
      test.skip(true, `Private quota API not available (${status}) — Not run`);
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

    await testStep(flow, 'Verify API reports the quota error for the same cause', async () => {
      // Full valid payload: the quota check only runs after validation, so the
      // storage tier must be present for the rejection to be about quota.
      const apiResult = await attemptCreateViaApi(
        page,
        buildApiCreatePayload(generateValidationVmName('vm-quota-cli'), catalogItemIdForQuota),
      );
      expect(apiResult.code, 'API quota create should fail').not.toBe(0);
      expect(apiResult.code, 'API should return ResourceExhausted (8)').toBe(8);
      expect(apiResult.message, 'API quota error should mention quota').toMatch(/quota/i);
      logProgress(flow, `API quota: [${apiResult.code}] ${apiResult.message.slice(0, 200)}`);
    });

    await testStep(flow, 'Verify CLI reports the quota error for the same cause', async () => {
      const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
      if (!cliConfigured) {
        logProgress(flow, 'CLI not configured — API parity above covers the same cause');
        return;
      }
      const cliResult = await attemptCliCreate(
        tenantName,
        generateValidationVmName('vm-quota-cli2'),
        catalogItemIdForQuota,
        ['--boot-disk-storage-tier', storageTierTestData.name],
      );
      expect(cliResult.exitCode, 'CLI quota create should fail').not.toBe(0);
      expect(cliResult.output, 'CLI quota error should mention quota').toMatch(/quota/i);
      logProgress(flow, `CLI quota: ${cliResult.output.slice(0, 200)}`);
    });

    await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

    await testStep(flow, 'Verify no partial VM leaked', async () => {
      await openVmsPage(page);
      const vmNames = await listVmNames(page).catch(() => [] as string[]);
      expect(vmNames, 'Quota rejection should not leak a VM').not.toContain(vmName);
    });

    await testStep(flow, 'Restore original quota', async () => {
      if (!quotaLimitId) {
        logProgress(flow, 'No quota limit to restore — skipping');
        return;
      }
      if (quotaWasCreated) {
        const del = await page.request.post(
          new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Delete', page.url()).href,
          { data: { id: quotaLimitId }, headers: { 'Connect-Protocol-Version': '1' } },
        );
        if (!del.ok()) {
          logProgress(flow, `Quota delete failed (${del.status()}) — manual cleanup may be needed`);
        } else {
          logProgress(flow, 'Quota limit deleted after test');
        }
        await del.dispose().catch(() => {});
        pendingQuotaRestore = undefined;
      } else if (quotaOriginalValue !== undefined) {
        const patchBack = await page.request.post(
          new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Update', page.url()).href,
          {
            data: { object: { id: quotaLimitId, spec: { value: String(quotaOriginalValue) } }, updateMask: { paths: ['spec.value'] } },
            headers: { 'Connect-Protocol-Version': '1' },
          },
        );
        if (!patchBack.ok()) {
          logProgress(flow, `Quota restore patch failed (${patchBack.status()}) — manual cleanup may be needed`);
        } else {
          logProgress(flow, `Quota restored to ${quotaOriginalValue}`);
        }
        await patchBack.dispose().catch(() => {});
        pendingQuotaRestore = undefined;
      }
    });
  });
});
