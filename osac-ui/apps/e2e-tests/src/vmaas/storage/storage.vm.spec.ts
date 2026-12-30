import { type BrowserContext, expect, test } from '@playwright/test';

import { verifyIsolation } from './storage_isolation';
import { storageBlockedReason, storagePrerequisitesBlocked } from './storage_prerequisites';
import { provisionTenant, takeTenants } from './storage_session';
import {
  cancelVmDeletion,
  closeStorageHelp,
  expectDeleteWarning,
  expectStorageSection,
  openStorageHelp,
} from './storage_ui';
import { type RegisteredStorage, createRegisteredStorageVm } from './storage_vm_flow';
import { deleteOwnedVm, findVm, recordVm, takeVmOwnerships } from './storage_vm_ownership';
import { VmDetailsPage } from '../../../../../libs/locators/vms';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';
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
 *
 * Run state and who drains it: besides this file's run object (the flow tag
 * and the isolation test's second browser context), the run's state lives
 * in the VM registry (storage_vm_ownership.ts) and the tenant registry
 * (storage_session.ts). afterEach is the only drainer of both registries:
 * it unwinds every run-owned VM newest-first, then the tenants, retaining
 * them whenever anything failed, since deleting a tenant with uncertain
 * state destroys evidence.
 *
 * Module map (one line per helper module):
 * - storage_env → the environment contract
 * - storage_journal → atomic run-scoped journals
 * - storage_api → Connect-body rules + verified absence
 * - storage_session → tenant registry + provisioning
 * - storage_tenant_fixture → tenant/user/SSH-key lifecycle
 * - storage_identity → Keycloak provisioning
 * - storage_prerequisites → catalog/image/type + the blocked gate
 * - storage_vm_ownership → VM journal + guarded delete
 * - storage_vm_flow → the wizard + registered-volume oracle
 * - storage_ui → Storage-section page helpers
 * - storage_isolation → the TC-UI-05 matrix
 */

/** Flow tag shared by every journey in this suite, for step and log prefixes. */
const flow = 'vm-storage';
const lifecycleTimeout = 600_000;

// Second browser context for the isolation test, closed in afterEach.
let secondContext: BrowserContext | undefined;

test.beforeEach(async () => {
  // A blocked prerequisites journal means this deployment cannot run the
  // suite (provider admin cannot read private storage config); skip with the
  // recorded reason instead of failing mid-setup.
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
});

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
  const ownedTenants = takeTenants();
  const retainTenants = errors.length > 0;
  for (const tenant of ownedTenants) {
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
 * Journey: a VM with its boot disk plus one additional disk has a Storage
 * table that matches its public API records (TC-UI-01), survives a reload,
 * and is read-only with an explanatory help dialog (TC-UI-02).
 */
test('TC-UI-01, TC-UI-02 Show registered VM disks and read-only storage help', async ({
  page,
  browser,
}) => {
  // 2 × lifecycleTimeout = 1200s: provisioning + VM start 300s + volume registration 180s.
  test.setTimeout(lifecycleTimeout * 2);
  // Boot disk plus one additional disk: the smallest table where a boot
  // row and a non-boot row must both be right.
  const config = await provisionTenant(browser, page, flow);
  const registered = await createRegisteredStorageVm(page, 1, config, flow);
  await testStep(flow, 'Verify the Storage section matches the API records', async () => {
    await expectStorageSection(page, registered.volumes);
    // The same assertions must hold after a full reload, proving the table
    // is served state rather than a leftover from the create flow.
    await page.reload();
    await expectStorageSection(page, registered.volumes);
  });
  await testStep(flow, 'Open the read-only storage help', () => openStorageHelp(page));
  await testStep(flow, 'Close the storage help', () => closeStorageHelp(page));
});

/**
 * Journey: a six-disk VM pushes the volumes table past its five-row page
 * size (TC-UI-04), and the delete confirmation cross-checks the disk count
 * from the same journey.
 */
test('TC-UI-04 Paginate six registered VM disks', async ({ page, browser }) => {
  // 2 × lifecycleTimeout = 1200s: provisioning + VM start 300s + volume registration 180s.
  test.setTimeout(lifecycleTimeout * 2);
  const config = await provisionTenant(browser, page, flow);
  // Five additional disks plus the boot disk: the sixth row lands on page 2,
  // so the pager must appear and step through every disk exactly once.
  const registered = await createRegisteredStorageVm(page, 5, config, flow);
  await testStep(flow, 'Verify the Storage table paginates across all six disks', () =>
    expectStorageSection(page, registered.volumes),
  );
  // Cross-check the delete-confirmation disk count with a different number
  // of registered disks (TC-UI-06 verifies the full dialog journey with
  // two): the count must follow status.volumes, so six disks warn about six.
  await testStep(flow, 'Cross-check the six-disk delete warning', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    await expectDeleteWarning(page, 6);
    await cancelVmDeletion(page);
  });
});

/**
 * Journey: two tenants each get their own user and VM (TC-UI-05); each
 * tenant must see only its own storage — in the list, on the details page,
 * and through direct API calls — while its own keeps working.
 */
test('TC-UI-05 Keep registered storage isolated between tenants', async ({ page, browser }) => {
  // 1200s: 2 × (VM start 300s + volume registration 180s) + two tenant provisions.
  test.setTimeout(1_200_000);
  const baseURL = process.env.OSAC_UI_BASE_URL;
  if (!baseURL) {
    throw new Error('The UI base URL is required for the second browser context.');
  }

  // First tenant on the default page.
  const firstConfig = await provisionTenant(
    browser,
    page,
    flow,
    'Provision the first tenant and user',
  );
  const secondPage = await testStep(flow, "Open the second tenant's browser session", async () => {
    // The second tenant needs an isolated browser context so both sessions
    // stay logged in at the same time.
    secondContext = await browser.newContext({
      baseURL,
      ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
    });
    return secondContext.newPage();
  });
  const secondConfig = await provisionTenant(
    browser,
    secondPage,
    flow,
    'Provision the second tenant and user',
  );
  await testStep(flow, 'Check the two tenants are distinct', () => {
    // Two distinct identities are a precondition of the isolation matrix;
    // anything else means the fixture reused something.
    if (firstConfig.username === secondConfig.username) {
      throw new Error('Isolation requires two distinct tenant-user identities.');
    }
    // A pure guard has nothing to await; the resolved promise satisfies the
    // step contract so the check is reported as its own step.
    return Promise.resolve();
  });
  const first = await createRegisteredStorageVm(page, 1, firstConfig, `${flow}: first tenant`);
  const second = await createRegisteredStorageVm(
    secondPage,
    1,
    secondConfig,
    `${flow}: second tenant`,
  );
  await testStep(flow, 'Check the two VMs live in distinct tenants', () => {
    // The viewed resources must be equally distinct, or the matrix would
    // compare a tenant against itself.
    if (first.tenant === second.tenant || first.vmId === second.vmId) {
      throw new Error('Isolation requires resources in two distinct tenants.');
    }
    return Promise.resolve();
  });

  // Baseline for the matrix: each tenant's own Storage table must match its
  // API records first, so a later denial cannot be a side effect of a broken
  // own-storage view.
  await testStep(flow, 'First tenant: the Storage section shows its own disks', () =>
    expectStorageSection(page, first.volumes),
  );
  await testStep(flow, 'Second tenant: the Storage section shows its own disks', () =>
    expectStorageSection(secondPage, second.volumes),
  );

  // Both directions, in the original order: the second tenant views the
  // first, then the first views the second.
  await verifyIsolation(secondPage, second, first, flow, 'Second tenant');
  await verifyIsolation(page, first, second, flow, 'First tenant');
});

/**
 * Journey: on a run-owned VM with two registered disks, the delete
 * confirmation states exactly the attached-disk count — never individual
 * disk names (TC-UI-06). Cancel leaves the VM and its storage visible;
 * confirm removes the VM from the tenant's list. The zero-registered-volume
 * variant is Not run: a safe fixture that can hold a VM without volumes
 * arrives with the OSAC-9440 registration-pause fixture.
 */
test('TC-UI-06 Warn before deleting attached disks', async ({ page, browser }) => {
  // 2 × lifecycleTimeout = 1200s: VM start 300s + registration 180s + delete poll 180s.
  test.setTimeout(lifecycleTimeout * 2);
  const config = await provisionTenant(browser, page, flow);
  // One additional disk plus the boot disk: the smallest count that proves
  // the warning pluralizes and counts, rather than special-casing one disk.
  const registered = await createRegisteredStorageVm(page, 1, config, flow);
  await testStep(flow, 'Check the VM has exactly two registered disks', () => {
    if (registered.volumeIds.length !== 2) {
      throw new Error('TC-UI-06 requires exactly two registered disks.');
    }
    return Promise.resolve();
  });
  await testStep(flow, 'Open the delete confirmation', async () => {
    await openVmDeleteDialog(page, registered.vmName);
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await expect(deleteDialog.locator(...VmDetailsPage.deleteTitle)).toContainText(
      `Delete ${registered.vmName}?`,
    );
  });
  await testStep(flow, 'Verify the warning counts the attached disks', async () => {
    // Exactly two disks, stated as a count only: individual disk names must
    // never appear. Check the whole dialog text, not just elements whose full
    // text equals a name, so a name embedded in longer text is caught too.
    await expectDeleteWarning(page, 2);
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    for (const name of registered.volumeNames) {
      await expect(deleteDialog).not.toContainText(name);
    }
  });
  await testStep(flow, 'Cancel and verify the VM and its storage remain', async () => {
    await cancelVmDeletion(page);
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
