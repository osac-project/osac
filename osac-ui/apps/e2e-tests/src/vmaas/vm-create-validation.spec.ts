import { expect, test } from '@playwright/test';
import { access } from 'node:fs/promises';

import {
  type PendingQuotaRestore,
  buildQuotaRestorePayload,
  closeCreateWizard,
  expectVmNameValidationError,
  expectWizardSubmissionError,
  findVmIdViaApi,
  generateValidationVmName,
  getVmNameValidationMessage,
  invalidVmNameCases,
  isQuotaTestConfigured,
  parseQuotaLimitValue,
  pollForAbsentVm,
  reconcileCreatedQuotaLimits,
} from './vm-create-validation.helpers';
import { submitRunVm } from './vm_run';
import { VmCreatePage } from '../../../../libs/locators/vms';
import { runOsacCommand } from '../../../../libs/osac-cli/src/cli';
import {
  expectComputeInstanceAbsentByName,
  findComputeInstanceIdByName,
} from '../../../../libs/osac-cli/src/compute_instance';
import {
  launchCatalogItem,
  openCatalogItemDetails,
} from '../../../../libs/test-utils/src/catalog.page';
import { selectOption } from '../../../../libs/test-utils/src/general/form_controls';
import { logout, openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { openCatalogPage } from '../../../../libs/test-utils/src/main.page';
import { getOwnedSshKey } from '../../../../libs/test-utils/src/secrets.page';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  deleteVmById,
  listVmNames,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';
import { readSshKeyRunState } from '../shared/run_state';
import {
  catalogTestData,
  catalogTestRunId,
  instanceTypeTestData,
  storageTierTestData,
  tenantName,
  tenantNameOrSkip,
} from '../shared/test_data';

/**
 * VM-10 — the negative-validation matrix for VM creation (OSAC-8911).
 *
 * Parity: every journey submits a Create the server must refuse and
 * proves all three surfaces reject the same cause — the UI wizard, the
 * public Connect API called with the browser's own session, and (when
 * OSAC_CLI_PATH or OSAC_CLI_CONFIG is set) the osac CLI. The same field
 * and the same reason must surface everywhere; wording may differ.
 *
 * The four groups and what they prove:
 * - Invalid names (5 cases, one per Yup rule): the wizard's inline
 *   helper error (metadata-name-helper-error) blocks the create, no VM
 *   appears in the tenant list, the API answers InvalidArgument (3)
 *   naming metadata.name, and the CLI rejects with a name-related
 *   error. Cases come from invalidVmNameCases and are asserted with
 *   expectVmNameValidationError.
 * - Duplicate name: provision a real baseline VM through the wizard to
 *   Running (fillWizardUpToReview + submitRunVm + waitForVmToBeRunning),
 *   then submit a second create with the same name — UI alert, API
 *   AlreadyExists (6), CLI same-cause text.
 * - Missing required fields: one UI case (the empty boot-disk size
 *   blocks Next with a required error, no VM created) and one
 *   server-side case (buildApiCreatePayload minus boot_disk.storage_tier
 *   is rejected). The group's contract note explains why project and
 *   instance_type cases are unreachable on this fixture.
 * - Quota exceeded (opt-in): set the private QuotaLimits
 *   compute.vcpus=0 through the browser session, prove the rejection is
 *   about quota on every surface, leave no partial VM behind, and
 *   restore the original quota. The toggle is the OSAC_QUOTA_TENANT env
 *   var (isQuotaTestConfigured); the journey is reported "Not run"
 *   when it is unset.
 *
 * Shared mechanics: the wizard route cannot be left by sidebar
 * navigation and a dirty wizard blocks Cancel behind the
 * "Discard unsaved changes?" modal — closeCreateWizard handles both.
 * Connect error codes arrive as strings; CONNECT_CODE_MAP maps them to
 * the gRPC numbers the parity assertions use. buildApiCreatePayload is
 * the probe-verified minimal payload the server accepts.
 */

/** Flow tag shared by every journey in this suite, for step and log prefixes. */
const flow = 'vm-create-validation';

// Serial: the file-scoped cleanup state (ownedVmNames, pendingQuotaRestore)
// assumes one journey runs at a time.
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
  const codeLabel =
    typeof rawCode === 'string' || typeof rawCode === 'number'
      ? String(rawCode)
      : `http_${response.status()}`;
  return {
    code,
    message: `${codeLabel}: ${message}`,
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
 * Fill every wizard step from General through Networking with valid,
 * run-owned values, stopping with the wizard ready to submit from Review.
 * Used as the baseline create for the duplicate journey and the quota
 * journey's valid create.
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
    // Stay on the tenant default network and leave auto-external-IP off: the
    // lab cluster has no ExternalIPPool, and requesting one fails the create.
    await expect(page.locator(...VmCreatePage.useTenantDefaultNetwork)).toBeChecked();
    await page.getByRole(...VmCreatePage.next).click();
  });

  await testStep(flow, 'Select SSH key for baseline VM', async () => {
    const sshKey = await readSshKeyRunState(catalogTestRunId);
    if (!sshKey) {
      throw new Error('SSH key missing for baseline');
    }
    await selectOption(page, VmCreatePage.sshPublicKey, sshKey.name, 0, true);
    await page.getByRole(...VmCreatePage.next).click();
  });
};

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
// CLI parity helper — the CLI step runs only when a CLI is configured
// ---------------------------------------------------------------------------

/**
 * Run the CLI `create computeinstance` and return its exit code plus the
 * combined output, so parity assertions can match either stream. Extra
 * flags (e.g. --boot-disk-storage-tier) let the create pass validation
 * and reach the duplicate or quota check, mirroring the API probe payload.
 */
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

// VMs created by this file, registered before provisioning starts so a
// journey that fails midway still gets its cleanup in afterEach.
const ownedVmNames: string[] = [];

// Quota save/restore contract: the quota journey records what it changed
// here — a limit it created (deleted on restore) or an existing limit it
// patched to 0 (the remembered exact value patched back). The record for
// a created limit is written BEFORE the create request leaves, carrying
// the run-owned unique limit name and the exact scope, so a response
// that is lost, times out or arrives malformed still leaves afterEach a
// record to reconcile the limit by. The journey restores on the happy
// path and clears this; afterEach owns whatever is left, so a failed
// journey cannot silently leave the tenant's real quota at zero. The
// safety net only logs restore failures — the original test error stays
// visible — which is a residual risk, not a leak-proof guarantee.
let pendingQuotaRestore: PendingQuotaRestore | undefined;

// The session the page is currently on: the quota journey and the
// afterEach quota restore log in as the provider admin, and the VM
// cleanup must run on the tenant session — deleteVmById drives the
// tenant VM pages, which the admin shell does not register.
let pageOnAdminSession = false;

/**
 * Drain the file's run state: first any quota restore the journey did not
 * finish (Connect-protocol calls through the browser session, same as the
 * journey used), then every owned VM — every name a journey submitted a
 * Create for, negative probes included. Existence is settled by the
 * browser-authenticated public API before the UI is touched: a name the
 * server correctly rejected is logged absent and skipped, a lookup
 * failure fails cleanup instead of masquerading as absence, and a name a
 * server bug accepted is deleted through its API-found details page and
 * confirmed absent through the API and, when configured, the CLI. The
 * quota restore is a best-effort safety net and only logs failures; VM
 * cleanup failures fail the afterEach instead, so a VM that could not be
 * deleted can never hide behind a green test. Playwright reports the
 * afterEach error next to the original test failure, so nothing is
 * masked.
 */
test.afterEach(async ({ page }) => {
  const tName = tenantName;
  try {
    if (pendingQuotaRestore) {
      const pending = pendingQuotaRestore;
      pendingQuotaRestore = undefined;
      try {
        // The private QuotaLimits API is admin-scoped; if the page is on a
        // tenant session (the common failure case), switch to admin first.
        const adminUsername = process.env.OSAC_ADMIN_USERNAME ?? '';
        const adminPassword = process.env.OSAC_ADMIN_PASSWORD ?? '';
        if (adminUsername && adminPassword) {
          await logout(page).catch(() => {});
          await openAndLogin(page, '/', adminUsername, adminPassword, 'admin').catch(() => {});
          pageOnAdminSession = true;
        }
        if (pending.kind === 'patched') {
          // Restore the exact original int64 string — never a Number
          // round-trip — through the documented spec.value update mask.
          const patchBack = await page.request.post(
            new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Update', page.url()).href,
            {
              data: buildQuotaRestorePayload(pending.limitId, pending.originalValue),
              headers: { 'Connect-Protocol-Version': '1' },
            },
          );
          if (!patchBack.ok()) {
            logProgress(
              flow,
              `afterEach quota restore failed (${patchBack.status()}) — manual cleanup may be needed`,
            );
          } else {
            logProgress(flow, `afterEach quota restored to ${pending.originalValue}`);
          }
          await patchBack.dispose().catch(() => {});
        } else if (pending.limitId) {
          const del = await page.request.post(
            new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Delete', page.url()).href,
            { data: { id: pending.limitId }, headers: { 'Connect-Protocol-Version': '1' } },
          );
          if (!del.ok()) {
            logProgress(
              flow,
              `afterEach quota delete failed (${del.status()}) — manual cleanup may be needed`,
            );
          } else {
            logProgress(flow, 'afterEach quota limit deleted');
          }
          await del.dispose().catch(() => {});
        } else {
          // The create's response was lost or unreadable, so the limit has
          // no recorded id: reconcile through the documented List by the
          // run-owned name and exact scope. The window is bounded because
          // a create that lost its response may still commit afterwards —
          // an empty list right now would not prove it never will.
          const foundIds = await reconcileCreatedQuotaLimits(page, pending);
          if (foundIds.length === 0) {
            logProgress(
              flow,
              `afterEach found no quota limit "${pending.limitName}" for tenant ` +
                `${pending.tenant} — if the create was still in flight it may appear ` +
                'later and need manual cleanup',
            );
          } else {
            for (const foundId of foundIds) {
              const del = await page.request.post(
                new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Delete', page.url()).href,
                { data: { id: foundId }, headers: { 'Connect-Protocol-Version': '1' } },
              );
              if (!del.ok()) {
                logProgress(
                  flow,
                  `afterEach quota delete failed (${del.status()}) — manual cleanup may be needed`,
                );
              } else {
                logProgress(flow, `afterEach quota limit ${foundId} deleted`);
              }
              await del.dispose().catch(() => {});
            }
          }
        }
      } catch (error) {
        logProgress(
          flow,
          `afterEach quota restore error: ${error instanceof Error ? error.message : String(error)}`,
        );
      }
    }

    if (!tName || ownedVmNames.length === 0) {
      return;
    }

    // The quota restore above — or the journey's own restore step —
    // leaves the page on the admin session. deleteVmById drives the
    // tenant VM pages, which the admin shell does not register, so
    // re-establish the tenant session before the cleanup loop.
    if (pageOnAdminSession) {
      const credentialsFile = tenantCredentialsFilePath(tName);
      const tenantCredentials = await readTenantCredentials(credentialsFile);
      await logout(page).catch(() => {});
      await openAndLogin(
        page,
        '/',
        tenantCredentials.username,
        tenantCredentials.password,
        'tenant_admin',
      );
      pageOnAdminSession = false;
    }

    // The CLI absence confirmation is optional parity after a real
    // deletion: without a configured CLI the browser deletion plus the
    // browser-API absence poll carry the cleanup, and names the API
    // already settled as absent skip the UI entirely.
    const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
    const cleanupFailures: string[] = [];
    for (const vmName of [...ownedVmNames]) {
      try {
        // The API decides existence first, so a rejected probe costs one
        // lookup and never drives the UI. The lookup fails closed: a
        // non-OK response or malformed payload fails cleanup instead of
        // masquerading as absence.
        const vmId = await findVmIdViaApi(page, vmName);
        if (!vmId) {
          logProgress(flow, `Cleanup: owned VM "${vmName}" already absent`);
          continue;
        }
        const cliVmId = cliConfigured
          ? await findComputeInstanceIdByName(tName, vmName).catch(() => undefined)
          : undefined;
        // The tenant list renders only its first page, so discovery from
        // the list can miss an owned VM; the API-found id is the way in.
        // deleteVmById opens /vms/<id> and verifies the exact route, the
        // URL id and the title naming the run-owned VM before deleting,
        // so an unrelated VM can never be deleted through this path.
        const deleted = await deleteVmById(page, vmId, vmName);
        if (!deleted) {
          // The details page did not verify as this VM's: either it
          // vanished between the lookup and the navigation, or the id
          // resolved to something else. The API settles which — never a
          // deletion through the paginated list.
          const stillPresent = await findVmIdViaApi(page, vmName);
          if (stillPresent) {
            throw new Error(
              `The details page for "${vmName}" (${vmId}) did not verify as this ` +
                'VM; refusing to delete through the tenant list, which may not show it.',
            );
          }
          logProgress(flow, `Cleanup: owned VM "${vmName}" disappeared before deletion`);
          continue;
        }
        // Deletion is confirmed through the browser-authenticated API —
        // the tenant list's first page is never the proof of removal.
        await pollForAbsentVm((name) => findVmIdViaApi(page, name), vmName, 60_000);
        if (cliVmId) {
          await expectComputeInstanceAbsentByName(tName, vmName);
        }
        logProgress(flow, `Cleanup: removed owned VM "${vmName}"`);
      } catch (error) {
        const detail = error instanceof Error ? error.message : String(error);
        logProgress(flow, `Cleanup failed for "${vmName}": ${detail}`);
        cleanupFailures.push(`"${vmName}": ${detail}`);
      }
    }
    if (cleanupFailures.length > 0) {
      throw new Error(
        `VM cleanup failed for ${cleanupFailures.length} owned VM(s) — a VM may still be ` +
          `running: ${cleanupFailures.join('; ')}`,
      );
    }
  } finally {
    ownedVmNames.length = 0;
  }
});

/**
 * Resolve the run's tenant and open an authenticated tenant_admin session.
 *
 * Every scenario needs the same preamble — skip when the tenant is not
 * configured, skip when its break-glass credentials are missing, then read
 * the credentials and log in as reported steps. This is the single owner of
 * that guard chain, so the skip reasons stay identical across scenarios.
 * Returns the tenant name; the session lives on the caller's page.
 */
const startTenantSession = async (
  page: import('@playwright/test').Page,
): Promise<string | undefined> => {
  const tenantName = tenantNameOrSkip();
  if (!tenantName) {
    test.skip(true, 'tenant_name not configured — Not run');
    return tenantName;
  }

  const credentialsFile = tenantCredentialsFilePath(tenantName);
  try {
    await access(credentialsFile);
  } catch {
    test.skip(true, `Tenant credentials not found at ${credentialsFile}`);
    return tenantName;
  }

  const tenantCredentials = await testStep(flow, 'Read tenant credentials', () =>
    readTenantCredentials(credentialsFile),
  );
  await testStep(flow, 'Log in as tenant_admin', () =>
    openAndLogin(page, '/', tenantCredentials.username, tenantCredentials.password, 'tenant_admin'),
  );
  pageOnAdminSession = false;
  return tenantName;
};

// ---------------------------------------------------------------------------
// Scenario 1 — Invalid names (5 cases)
// ---------------------------------------------------------------------------
//
// Contract note: one case per Yup test in resourceNameSchema
// (libs/ui-components/src/validation/resource-name.ts) and per way the
// server's ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ validateName regex can
// fail. UI, API and CLI must reject the same cause; the per-case mapping
// to the Yup rules and the regex lives beside invalidVmNameCases.

test.describe('VM-10 invalid names — UI and CLI reject the same cause', () => {
  for (const testCase of invalidVmNameCases) {
    /**
     * Journey (one per invalidVmNameCases entry): typing an invalid VM
     * name must be refused identically on every surface (VM-10). The
     * wizard shows the friendly inline helper error — or disables Next,
     * its other valid UX signal — without creating anything; the tenant
     * VM list stays empty of the name; the public API rejects the create
     * with InvalidArgument (3) pointing at metadata.name; and the CLI
     * refuses the same name with a name-related error.
     */
    test(`invalid name — ${testCase.reason} — UI shows friendly error and CLI reports metadata.name`, async ({
      page,
    }) => {
      test.setTimeout(300_000);
      const tenantName = await startTenantSession(page);
      if (!tenantName) {
        return;
      }

      const invalidName = testCase.value;

      const { catalogItemId } = await openWizardToGeneral(page, tenantName);

      await testStep(
        flow,
        `Fill invalid VM name "${invalidName}" (${testCase.reason})`,
        async () => {
          await page.locator(...VmCreatePage.vmName).fill(invalidName);
          // Blur so the wizard runs its Yup validation without a submit.
          await page.locator(...VmCreatePage.vmName).blur();
        },
      );

      // UI surface: the inline helper error must carry the friendly copy,
      // or the wizard must at least disable its submit — both prove the
      // create is blocked before any request leaves the browser.
      let uiMessage: string | undefined;
      await testStep(
        flow,
        'Verify the wizard blocks the name with the inline helper error',
        async () => {
          await expectVmNameValidationError(page, testCase.expectedUiError);
          uiMessage = await getVmNameValidationMessage(page);
          logProgress(
            flow,
            `UI validation for "${invalidName}": ${uiMessage ?? '(disabled Next)'}`,
          );
        },
      );

      // The wizard cannot be left by sidebar navigation; dismiss it (the
      // discard confirmation is expected for a dirty form) before the
      // tenant VM list can be checked.
      await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

      await testStep(flow, 'Verify no VM was created with the invalid name', async () => {
        await openVmsPage(page);
        const vmNames = await listVmNames(page);
        expect(vmNames, `VM list should not contain invalid name "${invalidName}"`).not.toContain(
          invalidName,
        );
      });

      // API surface: replay the same invalid name as a direct Create
      // against the public API — the parity probe for the UI's block.
      // Registered before any surface submits it: the server is
      // expected to reject this name, but a wrongly accepted create
      // must still be cleaned up by afterEach.
      ownedVmNames.push(invalidName);
      await testStep(flow, 'Verify the API rejects the name with InvalidArgument (3)', async () => {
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

      // CLI surface: the same create through the osac CLI must fail for
      // the same reason. Without a configured CLI the API probe above
      // already covers the server-side cause.
      await testStep(
        flow,
        'Verify the CLI rejects the name with a name-related error',
        async () => {
          const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
          if (!cliConfigured) {
            logProgress(flow, 'CLI not configured — API parity above covers the same cause');
            return;
          }
          const cliResult = await attemptCliCreate(tenantName, invalidName, catalogItemId);
          expect(cliResult.exitCode, `CLI should reject invalid name "${invalidName}"`).not.toBe(0);
          expect(cliResult.output, 'CLI error should point at the name field').toMatch(/name/i);
          logProgress(flow, `CLI parity for "${invalidName}": ${cliResult.output.slice(0, 200)}`);
        },
      );
    });
  }
});

// ---------------------------------------------------------------------------
// Scenario 2 — Duplicate name
// ---------------------------------------------------------------------------
//
// Contract note: name uniqueness can only be proven against a VM that
// fully exists, so the journey provisions a real baseline through the
// wizard and waits for it to reach Running before attempting the
// duplicate. The second create must then be rejected with AlreadyExists
// (6) on every surface, while the baseline survives untouched — proving
// the rejection stopped the new create only.

test.describe('VM-10 duplicate name — second create is rejected', () => {
  /**
   * Journey: a name that is already taken must fail the second create
   * (VM-10). The baseline VM is provisioned through the wizard to
   * Running first, so the duplicate collides with a settled object; the
   * UI then reports already-exists (alert or helper text), the public
   * API answers AlreadyExists (6) and the CLI prints the same cause —
   * and the baseline VM is still there afterwards.
   */
  test('duplicate VM name — UI and CLI reject AlreadyExists for same name', async ({ page }) => {
    test.setTimeout(600_000);
    const tenantName = await startTenantSession(page);
    if (!tenantName) {
      return;
    }

    const dupName = generateValidationVmName('vm-dup');
    // Registered before provisioning: a journey that fails midway must
    // still have its baseline cleaned up by afterEach.
    ownedVmNames.push(dupName);

    const { catalogItemId } = await openWizardToGeneral(page, tenantName);
    await fillWizardUpToReview(page, dupName);

    await testStep(
      flow,
      `Provision the baseline VM "${dupName}" and record its run state`,
      async () => {
        const sshKey = await readSshKeyRunState(catalogTestRunId);
        if (!sshKey) {
          throw new Error('SSH key missing');
        }
        await submitRunVm(page, catalogTestRunId, dupName, sshKey);
      },
    );

    // The duplicate check only makes sense against a settled object: the
    // baseline must reach Running so the rejection is unambiguously about
    // the name of a real VM — and so the journey can also prove the
    // baseline survives the failed duplicate below.
    await testStep(flow, `Wait for baseline VM "${dupName}" to reach Running`, () =>
      waitForVmToBeRunning(page, dupName, 300_000),
    );

    await testStep(flow, 'Reopen wizard for duplicate attempt', async () => {
      await openCatalogPage(page);
      await openCatalogItemDetails(page, catalogTestData.name);
      await launchCatalogItem(page, catalogTestData.name);
      const sshKeyRunState = await readSshKeyRunState(catalogTestRunId);
      if (!sshKeyRunState) {
        throw new Error('The SSH key run state is required to reselect the project.');
      }
      await selectOption(page, VmCreatePage.project, sshKeyRunState.projectName, 0, true);
      await fillWizardUpToReview(page, dupName);
    });

    // UI surface: capture the wizard's own Create request so the verdict
    // is judged on the same submission the API/CLI parity steps replay,
    // then assert the rendered error itself — the wizard must display the
    // rejection (alert, helper text or toast), not just return it.
    await testStep(
      flow,
      'Submit the duplicate create and verify the UI reports already-exists',
      async () => {
        const [response] = await Promise.all([
          page
            .waitForResponse(
              (r) =>
                new URL(r.url()).pathname.endsWith('/osac.public.v1.ComputeInstances/Create') &&
                r.request().method() === 'POST',
              { timeout: 15_000 },
            )
            .catch(() => null),
          page.getByRole(...VmCreatePage.create).click(),
        ]);

        if (response) {
          const status = response.status();
          expect(status, 'Duplicate create should not succeed').not.toBe(200);
          const body: unknown = await response.json().catch(() => ({}));
          const message = JSON.stringify(body);
          expect(message, 'Duplicate error should mention already exists or duplicate').toMatch(
            /already exists|duplicate|already in use/i,
          );
          logProgress(flow, `UI duplicate error: ${message.slice(0, 300)}`);
        }

        // UI parity is a separate requirement from API rejection:
        // whichever surface the wizard uses, it must render the server's
        // duplicate error. PF6 inline alerts do not set role="alert", so
        // search by the error text itself on any element.
        const wizardError = page.getByText(/already exists|duplicate/i).first();
        await expect(wizardError, 'The wizard should display the duplicate error').toContainText(
          /already exists|duplicate/i,
          { timeout: 10_000 },
        );

        // The baseline must survive the rejection: the duplicate create
        // failed, so the tenant still holds exactly the original VM.
        // Checked through the browser-authenticated public API so the
        // assertion does not depend on the optional CLI.
        const baselineId = await findVmIdViaApi(page, dupName);
        expect(baselineId, 'Baseline VM should still exist after duplicate rejection').toBeTruthy();
      },
    );

    // API surface: replay the same create directly against the public API.
    await testStep(
      flow,
      'Verify the API rejects the duplicate with AlreadyExists (6)',
      async () => {
        const apiResult = await attemptCreateViaApi(
          page,
          buildApiCreatePayload(dupName, catalogItemId),
        );
        expect(apiResult.code, 'API duplicate should fail').not.toBe(0);
        expect(apiResult.code, 'API should return AlreadyExists (6)').toBe(6);
        expect(apiResult.message, 'API duplicate should mention already exists').toMatch(
          /already exists|duplicate/i,
        );
        logProgress(flow, `API duplicate: [${apiResult.code}] ${apiResult.message.slice(0, 200)}`);
      },
    );

    // CLI surface: the same create through the osac CLI must fail for the
    // same cause. Without a configured CLI the API probe above covers it.
    await testStep(flow, 'Verify the CLI rejects the duplicate with the same cause', async () => {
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
// Contract note (probe-verified on the lab deployment): the server auto-fills
// instance_type, project and boot-disk-size from the catalog item, so the
// only server-side required field is boot_disk.storage_tier (covered by the
// dedicated test below). On the UI side, project is always selected (the
// root project's name is the empty string) and instance_type is
// auto-selected — the typeahead re-selects the single visible option even
// after a manual clear — so neither "missing" state is reachable on this
// fixture. The boot-disk size is the one required field the UI can actually
// be left without — hence exactly one UI case and one server-side case.

test.describe('VM-10 missing required fields — required field errors', () => {
  const missingFieldCases = [
    {
      reason: 'missing boot disk size',
      expectedUiError: /disk size.*required|required/i,
    },
  ] as const;

  for (const testCase of missingFieldCases) {
    /**
     * Journey (one per missingFieldCases entry): the one required field
     * the UI can actually leave empty must stop the create in the wizard
     * (VM-10). Next is blocked with a required-field helper error on the
     * storage step, and no VM appears in the tenant list afterwards —
     * see the contract note above for why this is the only UI case.
     */
    test(`missing field — ${testCase.reason} — UI shows required error and blocks submission`, async ({
      page,
    }) => {
      test.setTimeout(300_000);
      const tenantName = await startTenantSession(page);
      if (!tenantName) {
        return;
      }

      const vmName = generateValidationVmName('vm-miss');

      await openWizardToGeneral(page, tenantName);

      await testStep(flow, 'Advance the wizard to the storage step with a valid name', async () => {
        await page.locator(...VmCreatePage.vmName).fill(vmName);
        await page.getByRole(...VmCreatePage.next).click();
        // The instance type is auto-selected (single option) and the disk
        // image is locked by the catalog item; both advance on their own.
        await page.getByRole(...VmCreatePage.next).click();
      });

      await testStep(
        flow,
        'Leave the boot-disk size empty and verify the required error blocks Next',
        async () => {
          await page.locator(...VmCreatePage.bootDisk).fill('');
          await page
            .getByRole(...VmCreatePage.next)
            .click()
            .catch(() => {});
          const helper = page.locator(...VmCreatePage.bootDiskHelperError);
          await expect(helper).toBeVisible({ timeout: 5_000 });
          await expect(helper).toContainText(testCase.expectedUiError);
        },
      );

      // The wizard cannot be left by sidebar navigation; dismiss it (the
      // discard confirmation is expected for a dirty form) before the
      // tenant VM list can be checked.
      await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

      await testStep(flow, 'Verify no VM was created for the missing-field case', async () => {
        await openVmsPage(page);
        const vmNames = await listVmNames(page);
        expect(vmNames, `VM list should not contain "${vmName}"`).not.toContain(vmName);
      });
    });
  }

  /**
   * Journey: the server-side half of the required-field matrix (VM-10).
   * The catalog item auto-fills instance_type, project and boot-disk
   * size, but a Create without the boot-disk storage tier is still
   * rejected — the wire-level required-field contract, answered with
   * InvalidArgument (3) naming the missing field. The UI never reaches
   * this state (its wizard always sends the tier), so the API is the
   * only surface that can prove it.
   */
  test('missing boot disk storage tier — server rejects the minimal payload', async ({ page }) => {
    test.setTimeout(300_000);
    const tenantName = await startTenantSession(page);
    if (!tenantName) {
      return;
    }

    const { catalogItemId } = await openWizardToGeneral(page, tenantName);
    await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

    // API surface: the probe payload minus the storage tier — the only
    // way to reach the server's own required-field check on this fixture.
    await testStep(
      flow,
      'Verify the API rejects the storage-tier-less payload with InvalidArgument (3)',
      async () => {
        const probeName = generateValidationVmName('vm-tier');
        // Registered before the request: the server is expected to reject
        // this create, but a wrongly accepted one must still be cleaned up
        // by afterEach. Cleanup settles existence through the API first,
        // so a rejected probe is logged absent without touching the UI.
        ownedVmNames.push(probeName);
        const apiResult = await attemptCreateViaApi(page, {
          metadata: { name: probeName },
          spec: { catalogItem: { id: catalogItemId, tenant: 'shared' } },
        });
        expect(apiResult.code, 'API should reject the incomplete payload').not.toBe(0);
        expect(apiResult.code, 'API should return InvalidArgument (3)').toBe(3);
        expect(apiResult.message, 'API should name the missing storage tier').toMatch(
          /boot_disk\.storage_tier/i,
        );
        logProgress(
          flow,
          `API missing storage tier: [${apiResult.code}] ${apiResult.message.slice(0, 200)}`,
        );
      },
    );
  });
});

// ---------------------------------------------------------------------------
// Scenario 4 — Quota exceeded (opt-in)
// ---------------------------------------------------------------------------
//
// Contract note: this group is the suite's only private-API mutation. It
// runs only when OSAC_QUOTA_TENANT is set (the toggle lives in
// isQuotaTestConfigured); otherwise the journey is reported "Not run" and
// no quota is touched. The override is recorded in pendingQuotaRestore
// and restored by the journey on the happy path, with afterEach as the
// safety net — see the comment beside pendingQuotaRestore above.

test.describe('VM-10 quota exceeded — opt-in, no leak, quota restored', () => {
  /**
   * Journey: a create that passes validation but exceeds the tenant's
   * compute.vcpus quota must be refused (VM-10) — the UI reports the
   * quota error, the public API answers with a quota-exceeded code
   * (ResourceExhausted or FailedPrecondition) and the
   * CLI prints the same cause — while no partial VM is left behind and
   * the tenant's original quota is restored before the journey ends.
   */
  test('quota exceeded — UI and CLI report quota, no partial resources', async ({ page }) => {
    test.setTimeout(300_000);

    if (!isQuotaTestConfigured()) {
      test.skip(true, 'Quota test requires OSAC_QUOTA_TENANT — Not run');
      return;
    }

    // The private QuotaLimits API is provider-admin-scoped; a tenant session
    // gets 403. Log in as the admin first, create the override, then switch
    // to the tenant session for the wizard part.
    const adminUsername = process.env.OSAC_ADMIN_USERNAME ?? '';
    const adminPassword = process.env.OSAC_ADMIN_PASSWORD ?? '';
    if (!adminUsername || !adminPassword) {
      test.skip(true, 'Quota test requires OSAC_ADMIN_USERNAME/PASSWORD — Not run');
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
    // Registered before provisioning: a journey that fails midway must
    // still have its (possibly partial) VM cleaned up by afterEach.
    ownedVmNames.push(vmName);

    let catalogItemIdForQuota = '';
    let quotaLimitId: string | undefined;
    let quotaWasCreated = false;
    let quotaOriginalValue: string | undefined;
    // Every extra name this journey submits a create for — the API probe
    // and, when configured, the CLI probe. Each is registered in
    // ownedVmNames before its request and re-checked in the leak step.
    const quotaProbeNames: string[] = [];

    // Admin phase: create the quota override through the private API.
    await testStep(flow, 'Log in as provider admin for the quota override', () =>
      openAndLogin(page, '/', adminUsername, adminPassword, 'admin'),
    );
    pageOnAdminSession = true;

    // Save/restore: the record exists before the request leaves. The
    // limit name is run-owned and unique, so anything that later matches
    // it in the exact tenant/project scope is this journey's creation — a
    // preexisting limit can never match — and a create whose response is
    // lost, times out or arrives malformed still leaves afterEach a name
    // and scope to reconcile by. afterEach can then undo the override
    // even if the journey never reaches its own restore step or the
    // create response never arrives.
    const quotaLimitName = `limit-compute-vcpus-${generateValidationVmName('q').slice(-8)}`;
    pendingQuotaRestore = {
      kind: 'created',
      limitName: quotaLimitName,
      tenant: tenantName,
      project: '',
      dimension: 'compute.vcpus',
    };

    await testStep(
      flow,
      'Create tenant quota override for compute.vcpus=0 (private API as admin)',
      async () => {
        const createRes = await page.request.post(
          new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Create', page.url()).href,
          {
            data: {
              object: {
                metadata: {
                  name: quotaLimitName,
                  tenant: tenantName,
                  project: '',
                },
                spec: { dimension: 'compute.vcpus', value: '0', scope: 'QUOTA_SCOPE_TENANT' },
              },
            },
            headers: { 'Connect-Protocol-Version': '1' },
          },
        );
        if (createRes.ok()) {
          const created = (await createRes.json().catch(() => ({}))) as {
            object?: { id?: unknown };
            id?: unknown;
          };
          await createRes.dispose().catch(() => {});
          const createdId = created.object?.id ?? created.id;
          if (typeof createdId === 'string' && createdId.length > 0) {
            quotaLimitId = createdId;
            quotaWasCreated = true;
            if (pendingQuotaRestore?.kind === 'created') {
              pendingQuotaRestore = { ...pendingQuotaRestore, limitId: createdId };
            }
            logProgress(
              flow,
              `Quota limit created ${createdId} compute.vcpus=0 for tenant ${tenantName}`,
            );
            return;
          }
          // A malformed success: the limit may well exist, so the
          // pre-recorded name stays for afterEach to reconcile — never a
          // silent skip with nothing recorded.
          logProgress(
            flow,
            `Quota create ok but no id in response: ${JSON.stringify(created).slice(0, 500)} — ` +
              'afterEach will reconcile by name',
          );
          test.skip(true, 'Quota create response missing id — Not run');
          return;
        }

        const createText = await createRes.text().catch(() => '');
        const status = createRes.status();
        await createRes.dispose().catch(() => {});
        if (status === 409 || /already exists/i.test(createText)) {
          // Dimension already has an override — list and patch existing.
          // Only the tenant-scoped limit matches: without the project
          // condition the filter also admits project-scoped limits, and
          // the first item could be a project override instead of the
          // tenant's.
          logProgress(flow, `Quota create conflict (${status}), listing existing limits`);
          const tenantScopedFilter =
            `this.spec.dimension == "compute.vcpus" && ` +
            `this.metadata.tenant == "${tenantName}" && ` +
            `this.metadata.project == ""`;
          const listRes = await page.request.post(
            new URL('/api/fulfillment/osac.private.v1.QuotaLimits/List', page.url()).href,
            {
              data: { filter: tenantScopedFilter },
              headers: { 'Connect-Protocol-Version': '1' },
            },
          );
          if (!listRes.ok()) {
            logProgress(flow, `Quota list failed (${listRes.status()}) — Not run`);
            test.skip(true, 'Private quota API not available — Not run');
            return;
          }
          const listBody = (await listRes.json().catch(() => ({}))) as {
            items?: Array<{
              id?: unknown;
              metadata?: { tenant?: unknown; project?: unknown };
              spec?: { dimension?: unknown; value?: unknown };
            }>;
          };
          await listRes.dispose().catch(() => {});
          // The CEL filter scopes the list, but the identity is verified
          // client-side too before the existing limit is touched.
          const existing = Array.isArray(listBody.items)
            ? listBody.items.find(
                (item) =>
                  item?.metadata?.tenant === tenantName &&
                  item?.metadata?.project === '' &&
                  item?.spec?.dimension === 'compute.vcpus',
              )
            : undefined;
          if (!existing || typeof existing.id !== 'string' || existing.id.length === 0) {
            logProgress(
              flow,
              `No existing quota limit found despite 409: ${JSON.stringify(listBody).slice(0, 500)} — Not run`,
            );
            test.skip(true, 'Quota limit not found for patch — Not run');
            return;
          }
          let originalValue: string;
          try {
            // The original value must be exactly restorable before the
            // real quota is mutated; an unreadable value aborts here.
            originalValue = parseQuotaLimitValue(existing.spec?.value);
          } catch (error) {
            pendingQuotaRestore = undefined;
            logProgress(
              flow,
              `Existing quota limit has an unreadable value: ${
                error instanceof Error ? error.message : String(error)
              } — Not run`,
            );
            test.skip(true, 'Existing quota limit value is not a valid int64 — Not run');
            return;
          }
          quotaLimitId = existing.id;
          quotaOriginalValue = originalValue;
          // Never delete a preexisting limit: the record switches to a
          // patch-back of the captured original value.
          pendingQuotaRestore = {
            kind: 'patched',
            limitId: existing.id,
            originalValue,
          };
          const patchRes = await page.request.post(
            new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Update', page.url()).href,
            {
              data: {
                object: { id: quotaLimitId, spec: { value: '0' } },
                updateMask: 'spec.value',
              },
              headers: { 'Connect-Protocol-Version': '1' },
            },
          );
          if (!patchRes.ok()) {
            // The patch was refused: the existing limit was not mutated,
            // so there is nothing to restore.
            pendingQuotaRestore = undefined;
            logProgress(flow, `Quota patch failed (${patchRes.status()}) — Not run`);
            test.skip(true, 'Quota patch not authorized — Not run');
            return;
          }
          await patchRes.dispose().catch(() => {});
          logProgress(
            flow,
            `Quota limit patched ${quotaLimitId} compute.vcpus 0 (was ${originalValue})`,
          );
          return;
        }

        // The create was refused or failed in an unknown state: the
        // pre-recorded name stays, so afterEach reconciles once and
        // reports — which also covers a server that committed but failed
        // to answer.
        logProgress(flow, `Quota create failed (${status}): ${createText.slice(0, 500)} — Not run`);
        test.skip(true, `Private quota API not available (${status}) — Not run`);
      },
    );

    // Switch from the admin session to the tenant session for the wizard
    // part; the wizard's create must be submitted as the tenant user so
    // the quota check applies to the tenant's resources.
    const tenantCredentials = await readTenantCredentials(credentialsFile);
    await testStep(flow, 'Switch to the tenant session for the wizard', async () => {
      await logout(page);
      await openAndLogin(
        page,
        '/',
        tenantCredentials.username,
        tenantCredentials.password,
        'tenant_admin',
      );
      pageOnAdminSession = false;
    });

    const { catalogItemId } = await openWizardToGeneral(page, tenantName);
    catalogItemIdForQuota = catalogItemId;
    await fillWizardUpToReview(page, vmName);

    // UI surface: the wizard's own Create must be refused with a quota
    // error (captured response and the rendered message) — proving the
    // wizard surfaces the server's quota rejection rather than a generic
    // failure.
    await testStep(
      flow,
      'Submit the VM under the zero quota and verify the UI reports the quota error',
      async () => {
        const [response] = await Promise.all([
          page
            .waitForResponse(
              (r) =>
                new URL(r.url()).pathname.endsWith('/osac.public.v1.ComputeInstances/Create') &&
                r.request().method() === 'POST',
              { timeout: 15_000 },
            )
            .catch(() => null),
          page.getByRole(...VmCreatePage.create).click(),
        ]);
        if (response) {
          expect(response.status(), 'Quota create should fail').not.toBe(200);
          const body: unknown = await response.json().catch(() => ({}));
          expect(JSON.stringify(body), 'Quota error should mention quota').toMatch(/quota/i);
          logProgress(flow, `UI quota error: ${JSON.stringify(body).slice(0, 500)}`);
        }

        // UI parity is a separate requirement from API rejection: whichever
        // surface the wizard uses, it must render the server's quota error
        // in the submission alert — scoped to that container because the
        // review step renders the vm-quota-* name, which an unscoped
        // /quota/i text search would match with no error rendered at all.
        await expectWizardSubmissionError(page, /quota/i);
      },
    );

    // API surface: replay a fully valid create directly against the
    // public API — it must be refused for quota, not validation.
    await testStep(flow, 'Verify the API rejects the create with a quota error', async () => {
      // Full valid payload: the quota check only runs after validation, so the
      // storage tier must be present for the rejection to be about quota.
      const apiProbeName = generateValidationVmName('vm-quota-cli');
      // Registered before the request (the leak step still re-checks it
      // through quotaProbeNames): a wrongly accepted probe must be
      // cleaned up by afterEach; a rejected one is settled as absent
      // through the API in cleanup.
      quotaProbeNames.push(apiProbeName);
      ownedVmNames.push(apiProbeName);
      const apiResult = await attemptCreateViaApi(
        page,
        buildApiCreatePayload(apiProbeName, catalogItemIdForQuota),
      );
      expect(apiResult.code, 'API quota create should fail').not.toBe(0);
      expect([8, 9], 'API should return a quota-exceeded code').toContain(apiResult.code);
      expect(apiResult.message, 'API quota error should mention quota').toMatch(/quota/i);
      logProgress(flow, `API quota: [${apiResult.code}] ${apiResult.message.slice(0, 200)}`);
    });

    // CLI surface: the same create through the osac CLI must fail for the
    // same cause. Without a configured CLI the API probe above covers it.
    await testStep(flow, 'Verify the CLI rejects the create with a quota error', async () => {
      const cliConfigured = Boolean(process.env.OSAC_CLI_PATH || process.env.OSAC_CLI_CONFIG);
      if (!cliConfigured) {
        logProgress(flow, 'CLI not configured — API parity above covers the same cause');
        return;
      }
      const cliProbeName = generateValidationVmName('vm-quota-cli2');
      // Registered before the request (the leak step still re-checks it
      // through quotaProbeNames): a wrongly accepted probe must be
      // cleaned up by afterEach; a rejected one is settled as absent
      // through the API in cleanup.
      quotaProbeNames.push(cliProbeName);
      ownedVmNames.push(cliProbeName);
      const cliResult = await attemptCliCreate(tenantName, cliProbeName, catalogItemIdForQuota, [
        '--boot-disk-storage-tier',
        storageTierTestData.name,
      ]);
      expect(cliResult.exitCode, 'CLI quota create should fail').not.toBe(0);
      expect(cliResult.output, 'CLI quota error should mention quota').toMatch(/quota/i);
      logProgress(flow, `CLI quota: ${cliResult.output.slice(0, 200)}`);
    });

    await testStep(flow, 'Close the create wizard', () => closeCreateWizard(page));

    await testStep(flow, 'Verify no partial VM leaked', async () => {
      await openVmsPage(page);
      const vmNames = await listVmNames(page);
      expect(vmNames, 'Quota rejection should not leak a VM').not.toContain(vmName);
      for (const probeName of quotaProbeNames) {
        expect(vmNames, `Quota rejection should not leak probe VM "${probeName}"`).not.toContain(
          probeName,
        );
      }
    });

    // Switch back to the admin session to restore the quota through the
    // private API; a tenant session would get 403.
    await testStep(flow, 'Switch to admin for the quota restore', async () => {
      await logout(page);
      await openAndLogin(page, '/', adminUsername, adminPassword, 'admin');
      pageOnAdminSession = true;
    });

    // Happy-path half of the save/restore contract: undo the override here
    // and clear pendingQuotaRestore, so afterEach (the safety net for a
    // failed journey) finds nothing left to restore. A non-OK response
    // fails the step and leaves pendingQuotaRestore set — afterEach then
    // retries the restore, so the tenant cannot silently keep quota 0
    // behind a green test.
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
        const delOk = del.ok();
        const delStatus = del.status();
        await del.dispose().catch(() => {});
        if (!delOk) {
          throw new Error(
            `Quota delete failed (${delStatus}) — restore not confirmed; ` +
              'afterEach will retry it',
          );
        }
        logProgress(flow, 'Quota limit deleted after test');
        pendingQuotaRestore = undefined;
      } else if (quotaOriginalValue !== undefined) {
        const patchBack = await page.request.post(
          new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Update', page.url()).href,
          {
            // The exact int64 string — never a Number round-trip — through
            // the documented spec.value update mask.
            data: buildQuotaRestorePayload(quotaLimitId, quotaOriginalValue),
            headers: { 'Connect-Protocol-Version': '1' },
          },
        );
        const patchOk = patchBack.ok();
        const patchStatus = patchBack.status();
        await patchBack.dispose().catch(() => {});
        if (!patchOk) {
          throw new Error(
            `Quota restore patch failed (${patchStatus}) — restore not confirmed; ` +
              'afterEach will retry it',
          );
        }
        logProgress(flow, `Quota restored to ${quotaOriginalValue}`);
        pendingQuotaRestore = undefined;
      }
    });
  });
});
