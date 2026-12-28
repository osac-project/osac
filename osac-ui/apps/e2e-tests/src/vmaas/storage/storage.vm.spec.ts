import {
  type Browser,
  type BrowserContext,
  type Page,
  type Response,
  expect,
  test,
} from '@playwright/test';

import { assertStorageAccessDenied } from './storage_denial';
import { getStorageFixtureSettings, getStorageUserConfig } from './storage_env';
import { storageBlockedReason, storagePrerequisitesBlocked } from './storage_prerequisites';
import { StorageTenantFixture } from './storage_tenant_fixture';
import { closeStorageHelp, expectStorageSection, openStorageHelp } from './storage_ui';
import { type RegisteredStorage, createRegisteredStorageVm } from './storage_vm_flow';
import {
  type VolumeRecord,
  computeApi,
  deleteOwnedVm,
  findVm,
  readVm,
  recordVm,
  takeVmOwnerships,
  volumeApi,
} from './storage_vm_ownership';
import { VmDetailsPage, VmStorageSection, VmsMainPage } from '../../../../../libs/locators/vms';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';
import { openVmsPage } from '../../../../../libs/test-utils/src/vms.page';
import {
  confirmVmDeletion,
  openVmDeleteDialog,
  waitForVmToBeDeleted,
} from '../../../../../libs/test-utils/src/vms.page';

/**
 * VM Storage UI suite (OSAC-9313).
 *
 * Covers the registered-disks journey of the VM details page against a
 * deployed UI and its tenant public API:
 *
 * - TC-UI-01: the Storage section lists a registered VM's disks with size,
 *   tier and boot indicator, matching the tenant's public API records.
 * - TC-UI-02: the section is read-only (no Actions column, no add/edit
 *   controls) and its help dialog explains the disk lifecycle.
 * - TC-UI-04: six disks push the table past its five-row page size, so the
 *   pager steps through every disk exactly once.
 * - TC-UI-05: registered storage stays isolated between two tenants, in both
 *   directions and at every layer (UI list, details page, direct API).
 * - TC-UI-06: the delete confirmation states the attached-disk count; cancel
 *   keeps the VM, confirm removes it.
 *
 * Every test provisions its own run-owned tenant, user, SSH key and VM
 * through StorageTenantFixture and the run's catalog item, so nothing is
 * shared with other runs. afterEach deletes the run's VMs in reverse
 * creation order and then their tenants; any failure keeps the journals
 * (printed to stderr) and retains the tenants for recovery — an uncertain
 * deletion is never guessed at by name.
 */

const lifecycleTimeout = 600_000;

// Registry of fixture-owned tenants, drained by afterEach newest-first.
let tenants: StorageTenantFixture[] = [];
// Second browser context for the isolation test, closed in afterEach.
let secondContext: BrowserContext | undefined;

test.beforeEach(async () => {
  // A blocked prerequisites journal means this deployment cannot run the
  // suite (provider admin cannot read private storage config); skip with the
  // recorded reason instead of failing mid-setup.
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
});

/** The tenant-user session configuration; the fixture fills in the rest. */
const configured = () => getStorageUserConfig();

type StorageConfig = ReturnType<typeof configured> & {
  sshKey?: string;
  tenant?: string;
  sessionReady?: boolean;
};

/**
 * Provision a run-owned tenant (with its own user and SSH key) and return
 * the session config that tests use to act as that user. Skips the suite
 * when the fixture settings are incomplete, naming what is missing.
 */
const prepareConfig = async (
  browser: Browser,
  page: Page,
  config: StorageConfig,
): Promise<StorageConfig> => {
  const settings = getStorageFixtureSettings(config.tier);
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
  const tenant = new StorageTenantFixture(browser, page, settings);
  tenants.push(tenant);
  const credentials = await tenant.setup();
  // The project defaults to Root so the wizard preselects it; the SSH key is
  // the fixture's throwaway key so the VM is reachable only by this run.
  return {
    ...config,
    ...credentials,
    project: config.project || 'Root',
    sshKey: tenant.sshName,
    tenant: tenant.name,
    sessionReady: true,
  };
};

/**
 * Delete every run-owned VM newest-first, then their tenants. Anything that
 * fails keeps the journals (printed to stderr) and retains the tenants for
 * recovery — an uncertain deletion must never be guessed at by name.
 */
test.afterEach(async () => {
  // VMs first: a tenant cannot be deleted while its VMs exist.
  const records = takeVmOwnerships();
  const errors: unknown[] = [];
  for (const record of records) {
    try {
      await deleteOwnedVm(record);
    } catch (error) {
      errors.push(error);
    }
  }
  // Tenants only when every VM cleanup succeeded; otherwise keep them for a
  // human, since deleting a tenant with uncertain state destroys evidence.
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
  // The isolation test's second session goes away with its context.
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

/**
 * Journey: a one-disk VM's Storage table matches its public API records
 * (TC-UI-01), survives a reload, and is read-only with an explanatory help
 * dialog (TC-UI-02).
 */
test('TC-UI-01, TC-UI-02 Show registered VM disks and read-only storage help', async ({
  page,
  browser,
}) => {
  test.setTimeout(lifecycleTimeout * 2);
  const flow = 'vm-storage';
  // One VM with only its boot disk: the simplest table that must be right.
  const config = await testStep(flow, 'Provision a run-owned tenant and user', () =>
    prepareConfig(browser, page, configured()),
  );
  const registered = await createRegisteredStorageVm(page, 1, config, flow);
  await testStep(flow, 'Verify the Storage section matches the API records', async () => {
    await expectStorageSection(page, registered.volumes);
    // The same assertions must hold after a full reload, proving the table
    // is served state rather than a leftover from the create flow.
    await page.reload();
    await expectStorageSection(page, registered.volumes);
  });
  await testStep(flow, 'Open the read-only storage help', () => openStorageHelp(page));
  await closeStorageHelp(page);
});

/**
 * Journey: a six-disk VM pushes the volumes table past its five-row page
 * size (TC-UI-04), and the delete confirmation cross-checks the disk count
 * from the same journey.
 */
test('TC-UI-04 Paginate six registered VM disks', async ({ page, browser }) => {
  test.setTimeout(lifecycleTimeout * 2);
  const flow = 'vm-storage';
  const config = await testStep(flow, 'Provision a run-owned tenant and user', () =>
    prepareConfig(browser, page, configured()),
  );
  // Five additional disks plus the boot disk: the sixth row lands on page 2,
  // so the pager must appear and step through every disk exactly once.
  const registered = await createRegisteredStorageVm(page, 5, config, flow);
  // Cross-check the delete-confirmation disk count with a different number
  // of registered disks (TC-UI-06 verifies the full dialog journey with
  // two): the count must follow status.volumes, so six disks warn about six.
  await testStep(flow, 'Cross-check the six-disk delete warning', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await expect(deleteDialog.getByText(...VmDetailsPage.deleteWarning)).toHaveText(
      'This also permanently deletes 6 attached disks. This action cannot be undone.',
    );
    await deleteDialog.getByRole('button', { name: 'Cancel', exact: true }).click();
    await expect(deleteDialog).toBeHidden();
  });
});

/**
 * Journey: two tenants each get their own user and VM (TC-UI-05); each
 * tenant must see only its own storage — in the list, on the details page,
 * and through direct API calls — while its own keeps working.
 */
test('TC-UI-05 Keep registered storage isolated between tenants', async ({ page, browser }) => {
  test.setTimeout(1_200_000);
  const flow = 'vm-storage';
  const baseURL = process.env.OSAC_UI_BASE_URL;
  if (!baseURL) {
    throw new Error('The UI base URL is required for the second browser context.');
  }

  // First tenant on the default page, second tenant in an isolated browser
  // context so both sessions stay logged in at the same time.
  const firstConfig = await testStep(flow, 'Provision the first tenant and user', () =>
    prepareConfig(browser, page, configured()),
  );
  secondContext = await browser.newContext({
    baseURL,
    ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
  });
  const secondPage = await secondContext.newPage();
  const secondConfig = await testStep(flow, 'Provision the second tenant and user', () =>
    prepareConfig(browser, secondPage, configured()),
  );
  // Two distinct identities and two distinct tenants are preconditions of
  // the isolation matrix; anything else means the fixture reused something.
  if (firstConfig.username === secondConfig.username) {
    throw new Error('Isolation requires two distinct tenant-user identities.');
  }

  const first = await createRegisteredStorageVm(page, 1, firstConfig, flow);
  const second = await createRegisteredStorageVm(secondPage, 1, secondConfig, flow);
  if (first.tenant === second.tenant || first.vmId === second.vmId) {
    throw new Error('Isolation requires resources in two distinct tenants.');
  }

  // Run the isolation matrix once per direction.
  await testStep(flow, 'Verify the first tenant sees only its own storage', () =>
    checkIsolation(page, first, second),
  );
  await testStep(flow, 'Verify the second tenant sees only its own storage', () =>
    checkIsolation(secondPage, second, first),
  );
});

/**
 * One direction of the isolation matrix: `viewer` is the session of `own`'s
 * tenant and must be denied everything belonging to `foreign`, while its
 * own storage keeps working. Denials are checked at three layers: the UI
 * list, the details page, and direct API calls — and every response body
 * that passes through the session is scanned for foreign identifiers.
 */
const checkIsolation = async (
  viewer: Page,
  own: RegisteredStorage,
  foreign: RegisteredStorage,
): Promise<void> => {
  // Passive layer: record the body of every successful VM/Volume response
  // the page receives. None may mention any foreign identifier, and a body
  // that cannot be read counts as a leak rather than a pass.
  const forbidden = [foreign.vmId, foreign.vmName, ...foreign.volumeIds];
  const captured: Promise<boolean>[] = [];
  const captureResponse = (response: Response) => {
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
  };
  viewer.on('response', captureResponse);
  try {
    // Layer 1 — UI list: filtering by the foreign VM's name finds nothing.
    await openVmsPage(viewer);
    await viewer.getByRole(...VmsMainPage.nameFilter).fill(foreign.vmName);
    await expect(viewer.getByText(...VmsMainPage.noMatchingState)).toBeVisible();

    // Layer 2 — details page: opening the foreign VM by its ID must be
    // denied by the API with a Connect error whose body carries no foreign
    // data, and the page must render neither the foreign name nor a
    // volumes table. The response is awaited explicitly so its body can be
    // checked, not just the rendered page.
    const vmResponse = viewer.waitForResponse(
      (response) => {
        if (
          new URL(response.url()).pathname !== `${computeApi}/Get` ||
          response.request().method() !== 'POST'
        ) {
          return false;
        }
        const requestBody = response.request().postDataJSON() as { id?: string } | null;
        return requestBody?.id === foreign.vmId;
      },
      { timeout: 30_000 },
    );
    await viewer.goto(`/vms/${encodeURIComponent(foreign.vmId)}`);
    const deniedVm = await vmResponse;
    assertStorageAccessDenied(deniedVm.status(), await deniedVm.text(), foreign.vmId, forbidden);
    await expect(viewer.getByRole('heading', { name: foreign.vmName })).toHaveCount(0);
    await expect(viewer.getByRole(...VmStorageSection.volumesGrid)).toHaveCount(0);

    // Layer 3 — direct API: Volume Get for the foreign boot volume must be
    // denied the same way, requested through the page's session so cookies
    // and origin match a real client.
    const volumeDenial = await viewer.evaluate(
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
          return { status: response.status, body: await response.text() };
        } finally {
          clearTimeout(timer);
        }
      },
      {
        path: new URL(`${volumeApi}/Get`, viewer.url()).href,
        id: foreign.volumeIds[0],
      },
    );
    assertStorageAccessDenied(volumeDenial.status, volumeDenial.body, foreign.volumeIds[0], [
      ...forbidden,
      foreign.volumeIds[0],
    ]);

    // Layer 4 — own storage keeps working: the viewer's own VM still reads
    // through the same session, proving denials did not break the tenant.
    const ownVm = await readVm(viewer, own.vmId);
    expect(ownVm.id).toBe(own.vmId);
    const ownVolume = await viewer.evaluate(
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
          return { status: response.status, body: await response.text() };
        } finally {
          clearTimeout(timer);
        }
      },
      { path: new URL(`${volumeApi}/Get`, viewer.url()).href, id: own.volumeIds[0] },
    );
    expect(ownVolume.status).toBe(200);
    const ownVolumeRecord = JSON.parse(ownVolume.body) as { object?: VolumeRecord };
    expect(ownVolumeRecord.object?.id).toBe(own.volumeIds[0]);

    // Passive layer verdict: every captured body is now final.
    const leaks = (await Promise.all(captured)).filter(Boolean);
    if (leaks.length > 0) {
      throw new Error('A tenant-session response mentioned foreign storage identifiers.');
    }
  } finally {
    viewer.off('response', captureResponse);
  }
};

/**
 * Journey: on a run-owned VM with two registered disks, the delete
 * confirmation states exactly the attached-disk count — never individual
 * disk names (TC-UI-06). Cancel leaves the VM and its storage visible;
 * confirm removes the VM from the tenant's list. The zero-registered-volume
 * variant is Not run: a safe fixture that can hold a VM without volumes
 * arrives with the OSAC-9440 registration-pause fixture.
 */
test('TC-UI-06 Warn before deleting attached disks', async ({ page, browser }) => {
  test.setTimeout(lifecycleTimeout * 2);
  const flow = 'vm-storage';
  const config = await testStep(flow, 'Provision a run-owned tenant and user', () =>
    prepareConfig(browser, page, configured()),
  );
  // One additional disk plus the boot disk: the smallest count that proves
  // the warning pluralizes and counts, rather than special-casing one disk.
  const registered = await createRegisteredStorageVm(page, 1, config, flow);
  if (registered.volumeIds.length !== 2) {
    throw new Error('TC-UI-06 requires exactly two registered disks.');
  }

  // The storage check leaves the Storage help popover open.
  await closeStorageHelp(page);
  await testStep(flow, 'Open the delete confirmation', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await expect(deleteDialog.locator(...VmDetailsPage.deleteTitle)).toContainText(
      `Delete ${registered.vmName}?`,
    );
  });
  await testStep(flow, 'Verify the warning counts the attached disks', async () => {
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    const warning = deleteDialog.getByText(...VmDetailsPage.deleteWarning);
    // Exactly two disks, stated as a count only: individual disk names must
    // never appear. Check the whole dialog text, not just elements whose full
    // text equals a name, so a name embedded in longer text is caught too.
    await expect(warning).toHaveText(
      'This also permanently deletes 2 attached disks. This action cannot be undone.',
    );
    for (const name of registered.volumeNames) {
      await expect(deleteDialog).not.toContainText(name);
    }
  });
  await testStep(flow, 'Cancel and verify the VM and its storage remain', async () => {
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await deleteDialog.getByRole('button', { name: 'Cancel', exact: true }).click();
    await expect(deleteDialog).toBeHidden();
    await expectStorageSection(page, registered.volumes);
  });
  await testStep(flow, 'Confirm the delete and verify the VM leaves the list', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    await confirmVmDeletion(page, registered.vmName);
    await waitForVmToBeDeleted(page, registered.vmName);
    // The UI list no longer shows the VM; also verify through the tenant
    // public API that the ComputeInstance is confirmed absent before the
    // scenario's deletion is recorded as complete.
    await expect
      .poll(
        async () => ((await findVm(page, registered.vmId)) === undefined ? 'absent' : 'present'),
        {
          timeout: 180_000,
          intervals: [1_000, 2_000, 5_000],
        },
      )
      .toBe('absent');
  });
  await testStep(flow, 'Record the completed deletion', () => recordCompletedDeletion(registered));
});

/**
 * Mark the scenario's own deletion as recorded so afterEach does not retry
 * it. If this journal write fails, the record stays `created` and afterEach
 * re-runs the verified-absence path — which accepts the confirmed deletion
 * and records it again (see deleteOwnedVm).
 */
const recordCompletedDeletion = async (registered: RegisteredStorage): Promise<void> => {
  const record = registered.ownership;
  if (!record.vmId || record.vmId !== registered.vmId) {
    throw new Error('The deleted VM has no ownership journal record.');
  }
  // The scenario completed this deletion; afterEach must not retry it.
  await recordVm(record, 'deleted');
};
