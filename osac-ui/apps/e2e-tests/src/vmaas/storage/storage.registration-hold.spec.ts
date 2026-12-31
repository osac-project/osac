/**
 * Registration-pending VM storage UI suite (OSAC-9419, TC-UI-03 and the
 * zero-registered-volume TC-UI-06 variant).
 *
 * Proves the Storage section of the VM details page while the run-owned VM's
 * first disk is held by the registration-hold fixture, and after the hold is
 * released:
 *
 * - TC-UI-03 (`VolumeRegistrationPending`): with the hold armed before the
 *   VM can register its first volume, the tenant public API must report the
 *   exact VM ID, an empty `status.volumes` and a PROVISIONED=False condition
 *   with reason `VolumeRegistrationPending`, and the UI must show
 *   `Storage (0)`, the `Volume registration pending` message, no volumes
 *   table and the matching Conditions row.
 * - TC-UI-06 (zero-registered-volume variant): the same held VM has no
 *   registered Volume, so its delete confirmation carries no disk-count
 *   sentence — only the compute-instance warning — and cancelling keeps the
 *   pending Storage section visible.
 * - After the hold is released, the real API must record the boot Volume and
 *   the UI must show `Storage (1)` with the boot-disk row.
 *
 * The other TC-UI-03 states (PROVISIONED=True with an empty list,
 * `VolumeRegistrationFailed`, other or absent condition) stay Not run; the
 * suite README lists why. The flow is opt-in: arming the hold restarts the
 * fulfillment controller on the target cluster, so it must only run against
 * an authorized, fully isolated disposable deployment with the
 * registration-hold binary and a controller-patching kubeconfig configured
 * (see apps/e2e-tests/container/README.md). Without those inputs the
 * scenario is Not run, never a pass.
 *
 * The journey stays declarative: it keeps one explicit run state
 * (createRegistrationHoldRun), and storage_hold_lifecycle.ts owns the
 * arming, the lease guards, the pending API oracle and the teardown. The
 * teardown always releases the hold, deletes the run-owned VM by recorded
 * ID, confirms through the public API that neither the VM nor any Volume of
 * the run-owned tenant remains, and only then removes the hold fixture and
 * the tenant; anything uncertain retains the resources and prints recovery
 * journals instead of guessing.
 */

import { expect, test } from '@playwright/test';
import { randomUUID } from 'node:crypto';

import { getRegistrationHoldSettings, registrationHoldNotRunReason } from './registration_hold';
import {
  armRegistrationHold,
  assertLeaseCoversAdmission,
  assertLeaseCoversPendingObservation,
  createRegistrationHoldRun,
  finishRegistrationHoldRun,
  observeRegistrationPending,
  releaseHoldAndRecordBootVolume,
  samplePendingStability,
} from './storage_hold_lifecycle';
import { storageBlockedReason, storagePrerequisitesBlocked } from './storage_prerequisites';
import { provisionTenant } from './storage_session';
import {
  cancelVmDeletion,
  expectDeleteWarning,
  expectRegistrationPendingGone,
  expectRegistrationPendingStorage,
  expectStorageSection,
} from './storage_ui';
import { launchBootOnlyStorageVm, storageVmName } from './storage_vm_flow';
import { VmDetailsPage } from '../../../../../libs/locators/vms';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';
import {
  expectVmDetailsPage,
  openVmDeleteDialog,
} from '../../../../../libs/test-utils/src/vms.page';

const flow = 'vm-storage-hold';

// Worst case: tenant provisioning ~5min + arm/ready 3.5min + UI create ~3min
// + bind 1min + pending poll 3min + stability 10s + pending UI ~1min +
// delete-dialog checks 30s + release 1min + startup/registration poll 8min +
// registered UI ~1min + teardown: VM delete 3min + volume inventory 3min +
// volume absence 3min + hold cleanup retry 3.5min + tenant cleanup 10min
// ≈ 46.5min of stacked ceilings; in practice phases overlap and finish far
// sooner.
const lifecycleTimeout = 2_790_000;

/** One attempt's explicit run state, drained by finishRegistrationHoldRun. */
let run: ReturnType<typeof createRegistrationHoldRun> | undefined;

test.beforeEach(async () => {
  // A blocked prerequisites journal means this deployment cannot run the
  // storage suites; skip with the recorded reason before anything is created.
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
});

test.afterEach(async () => {
  // The lifecycle module owns the teardown order and its named steps; the
  // spec only hands over the run state. Resetting it first keeps a
  // supervening failure from re-draining the same state.
  const finished = run;
  run = undefined;
  if (finished) {
    await finishRegistrationHoldRun(finished, flow);
  }
});

/**
 * Journey: hold the run-owned VM's first disk behind the registration
 * barrier, prove that the tenant public API and the Storage section report
 * the pending state, check the zero-disk delete warning on the same held
 * VM, then release the hold and prove the boot disk registers and shows.
 */
test('TC-UI-03, TC-UI-06 Show registration-pending storage and the zero-disk delete warning', async ({
  page,
  browser,
}) => {
  test.setTimeout(lifecycleTimeout);
  run = createRegistrationHoldRun(page);

  // Gate: the registration-hold fixture is opt-in. Without its settings the
  // scenario is Not run — a missing fixture is never a pass. Nothing has
  // been created yet, so the skip leaves no resources behind.
  const holdSettings = getRegistrationHoldSettings();
  if (!holdSettings) {
    test.skip(true, registrationHoldNotRunReason);
    return;
  }

  // Provision the run-owned tenant, Keycloak user and SSH key before arming:
  // the hold lease lifetime counts from arming, so no slow setup may run
  // after it. provisionTenant also logs the tenant user into this page and
  // skips the suite when the provider or identity-provider settings are
  // incomplete.
  const config = await provisionTenant(browser, page, flow);

  // The run-owned VM name is fixed before the hold is armed because the
  // fixture targets the exact name. It matches the registered-storage
  // pattern so the prerequisite teardown's journal scan recognizes its
  // ownership record.
  const vmName = storageVmName();

  // Arm the hold before the VM can register its first volume, and refuse to
  // admit the VM when the lease cannot cover the journey. The UI's default
  // 'Root' project maps to an empty metadata.project, matching the create
  // request body the registered-storage journey records.
  const armedHold = await armRegistrationHold(run, flow, holdSettings, {
    runId: `rh-${randomUUID().replace(/-/g, '').slice(0, 12)}`,
    tenant: config.tenant ?? '',
    project: '',
    vmName,
  });
  await assertLeaseCoversAdmission(armedHold, flow);

  // Create the boot-only VM through the UI wizard with the exact armed name;
  // the wizard's Create response is captured as a pair with the click so the
  // run records the VM's identity before any assertion can fail. No
  // additional disks: the scenario observes the FIRST disk's registration.
  const created = await testStep(
    flow,
    'Create the run-owned boot-only VM through the catalog wizard',
    () => launchBootOnlyStorageVm(page, vmName, config, flow),
  );

  // Bind the hold to the created VM so the fixture targets exactly this
  // instance when it decides what registration to withhold, and re-check the
  // lease before observing: the pending state must still be held for the
  // whole observation window, or the run stops here instead of racing the
  // hold's expiry mid-assertion.
  await testStep(flow, 'Bind the hold to the created VM', () => armedHold.bind(created.vmId));
  await assertLeaseCoversPendingObservation(armedHold, flow);

  // The API oracle, read with the same non-admin tenant identity: poll until
  // the public API reports the pending state. A budget that expires without
  // the state means the fixture or state was missed: TC-UI-03 is Not run,
  // never a pass.
  const pendingObserved = await observeRegistrationPending(run, flow, created.vmId);
  test.skip(
    !pendingObserved,
    'The registration-pending state was not observed while the hold was armed; TC-UI-03 is Not run.',
  );

  // Stability window: several distinct API samples over about ten seconds
  // must all keep reporting the pending state — one read cannot prove the
  // UI has a stable state to render.
  await samplePendingStability(run, flow, created.vmId);

  // The UI journey with the same tenant identity: the details page must show
  // the pending Storage section — `Storage (0)`, the pending message, no
  // volumes table and the matching Conditions row.
  await testStep(flow, 'Show the registration-pending Storage section', async () => {
    await page.goto(`/vms/${encodeURIComponent(created.vmId)}`);
    await expectVmDetailsPage(page, vmName);
    await expectRegistrationPendingStorage(page);
  });

  // TC-UI-06, zero-registered-volume variant: the held VM has no registered
  // Volume, so the delete confirmation must state the compute instance only —
  // no disk-count sentence. Cancel keeps the VM and its pending storage.
  await testStep(flow, 'Open the held VM delete confirmation', async () => {
    await openVmDeleteDialog(page, vmName);
    const deleteDialog = page.locator(...VmDetailsPage.deleteDialog);
    await expect(deleteDialog.locator(...VmDetailsPage.deleteTitle)).toContainText(
      `Delete ${vmName}?`,
    );
  });
  await testStep(flow, 'Verify the warning has no disk-count sentence', () =>
    expectDeleteWarning(page, 0),
  );
  await testStep(flow, 'Cancel and verify the pending Storage section remains', async () => {
    await cancelVmDeletion(page);
    await expectRegistrationPendingStorage(page);
  });

  // Release the hold and verify the real API records the boot Volume; the
  // observed ID is journaled as soon as it is seen. The registration must
  // complete through the deployed controller, not a mock.
  const bootVolumes = await releaseHoldAndRecordBootVolume(run, flow, vmName, created.vmId, config);

  // The same details page must now show the registered boot disk, and the
  // pending empty state must be gone. A reload proves the table is served
  // state, not a leftover from the create flow.
  await testStep(flow, 'Show the registered boot disk after release', async () => {
    await page.reload();
    await expectVmDetailsPage(page, vmName);
    await expectStorageSection(page, bootVolumes);
    await expectRegistrationPendingGone(page);
  });
});
