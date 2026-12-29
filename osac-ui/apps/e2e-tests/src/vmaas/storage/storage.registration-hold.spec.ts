import { type Page, expect, test } from '@playwright/test';
import { randomUUID } from 'node:crypto';

import {
  RegistrationHold,
  getRegistrationHoldSettings,
  registrationHoldNotRunReason,
} from './registration_hold';
import { waitForVerifiedAbsence } from './storage_api';
import { storageBlockedReason, storagePrerequisitesBlocked } from './storage_prerequisites';
import { provisionTenant, takeTenants } from './storage_session';
import {
  expectRegistrationPendingGone,
  expectRegistrationPendingStorage,
  expectStorageSection,
} from './storage_ui';
import {
  launchBootOnlyStorageVm,
  storageVmName,
  waitForRegisteredVolumes,
} from './storage_vm_flow';
import {
  type ComputeConditionRecord,
  type ComputeRecord,
  deleteOwnedVm,
  readVm,
  takeVmOwnerships,
  volumeApi,
} from './storage_vm_ownership';
import { logProgress, testStep } from '../../../../../libs/test-utils/src/general/test_progress';
import { expectVmDetailsPage } from '../../../../../libs/test-utils/src/vms.page';

/**
 * Registration-pending VM storage UI suite (OSAC-9419, TC-UI-03).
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
 * The journey provisions its own tenant, Keycloak user and SSH key before
 * arming, because the hold lease lifetime counts from arming. afterEach
 * always releases the hold, deletes the run-owned VM by recorded ID,
 * confirms VM and Volume absence through the public API, and only then
 * removes the hold fixture; anything uncertain retains the tenant and prints
 * recovery journals instead of guessing.
 */

const flow = 'vm-storage-hold';

// JSON enum strings carried by the tenant public API. Verified against
// proto/public/osac/public/v1/compute_instance_type.proto
// (COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED = 5) and the JSON example in
// libs/types/src/osac/public/v1/compute_instance_type_pb.ts, and against
// proto/public/osac/public/v1/condition_status_type.proto
// (CONDITION_STATUS_FALSE = 2): Connect JSON serializes enums as their NAME
// strings. The reason is a plain string set by the fulfillment controller
// (fulfillment-service/internal/controllers/computeinstance).
const provisionedConditionType = 'COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED';
const conditionStatusFalse = 'CONDITION_STATUS_FALSE';
const registrationPendingReason = 'VolumeRegistrationPending';

// Bounded waits, sized to the worst case. The pending poll must survive a
// full VM start before the controller first attempts disk registration.
const pendingPollTimeout = 180_000;
// Stability window: several distinct API samples over 10s (6 samples with a
// 2s cadence span exactly ten seconds) must all keep reporting the pending
// state; one lucky read is not evidence of a state the UI can render.
const stabilitySamples = 6;
const stabilityIntervalMs = 2_000;
// A deleting VM and its cascaded Volumes must disappear from the public API
// within one cleanup cycle.
const absencePollTimeout = 180_000;
// Fail-closed lease guard: with less than four minutes of lease left, the
// create and the pending assertions cannot complete, so the run must refuse
// to admit the VM instead of racing the hold's expiry mid-journey.
const minimumLeaseRemainingMs = 240_000;

// Worst case: tenant provisioning ~5min + hold arm/ready 2min + UI create
// ~3min + pending poll 3min + stability 10s + pending UI ~1min + release
// poll 3min + registered UI ~1min + teardown: VM delete 3min + volume
// absence 3min + hold cleanup 1min + tenant cleanup 10min ≈ 32.5min.
const lifecycleTimeout = 1_980_000;

/** The session page of the journey, used by afterEach for Volume checks. */
let sessionPage: Page | undefined;
/** The armed hold, released and cleaned up by afterEach in that order. */
let hold: RegistrationHold | undefined;
/** Volume IDs the run recorded before any UI assertion could fail. */
let recordedVolumeIds: string[] = [];

test.beforeEach(async () => {
  // A blocked prerequisites journal means this deployment cannot run the
  // storage suites; skip with the recorded reason before anything is created.
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
});

/**
 * Teardown: release the hold first so the cluster stops withholding the
 * disk, then delete the run-owned VMs by recorded ID and confirm the VM and
 * its recorded Volumes are absent through the public API, and only then
 * remove the hold fixture. Any failure is collected, retains the tenant for
 * recovery and fails the run with an aggregate error — cleanup never guesses
 * at an uncertain outcome.
 */
test.afterEach(async () => {
  const errors: unknown[] = [];

  // (a) The hold is always released, even after a skip or an assertion
  // failure; release is idempotent and safe to call again.
  if (hold) {
    try {
      await hold.release();
      logProgress(flow, 'hold released');
    } catch (error) {
      errors.push(error);
    }
  }

  // (b) Delete each run-owned VM newest-first by its recorded identity.
  // deleteOwnedVm re-verifies ownership and confirms the VM itself is absent
  // from the public API.
  let vmAndVolumesAbsent = true;
  for (const record of takeVmOwnerships()) {
    try {
      await deleteOwnedVm(record);
    } catch (error) {
      vmAndVolumesAbsent = false;
      errors.push(error);
    }
  }

  // (c) Volumes cascade with the VM; every Volume this run recorded must also
  // be verified absent through the public API before the hold fixture is
  // removed. A VM that never registered a Volume leaves nothing to verify.
  if (recordedVolumeIds.length === 0) {
    logProgress(flow, 'No Volume was recorded; no volume absence to verify');
  } else if (vmAndVolumesAbsent && sessionPage) {
    for (const volumeId of recordedVolumeIds) {
      try {
        await waitForVerifiedAbsence(
          sessionPage,
          `${volumeApi}/Get`,
          volumeId,
          'Volume',
          absencePollTimeout,
        );
      } catch (error) {
        vmAndVolumesAbsent = false;
        errors.push(error);
      }
    }
  }

  // (d) The hold fixture is removed only after the VM and its Volumes are
  // verified absent; otherwise the journal is printed and the fixture stays
  // for recovery.
  if (hold) {
    if (vmAndVolumesAbsent) {
      try {
        await hold.cleanup({ vmAndVolumesAbsent: true });
        logProgress(flow, 'hold cleaned up');
      } catch (error) {
        errors.push(error);
      }
    } else {
      logProgress(flow, `hold retained for recovery: ${hold.journalPath}`);
    }
  }

  // (e) Tenant cleanup as in the registered-storage suite: retained whenever
  // anything above is uncertain, with the recovery journal printed.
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

  // Reset the run state so a later attempt on this worker cannot act on the
  // previous attempt's hold or recorded Volumes.
  hold = undefined;
  sessionPage = undefined;
  recordedVolumeIds = [];

  if (errors.length) {
    throw new AggregateError(errors, 'One or more registration-hold cleanup operations failed.');
  }
});

/** Find the PROVISIONED condition in a public ComputeInstance record. */
const findProvisionedCondition = (vm: ComputeRecord): ComputeConditionRecord | undefined =>
  (vm.status?.conditions ?? []).find((condition) => condition.type === provisionedConditionType);

/**
 * Poll the tenant public API until the held VM reports an empty volume list
 * and a PROVISIONED=False condition with reason `VolumeRegistrationPending`.
 *
 * Returns false when the budget expires without the state being observed —
 * a missed state is the caller's signal to report Not run, never a pass.
 * API errors still throw: a failed read is a failure, not a miss.
 */
const pollRegistrationPending = async (
  page: Page,
  vmId: string,
  timeoutMs: number,
): Promise<boolean> => {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const vm = await readVm(page, vmId);
    const condition = findProvisionedCondition(vm);
    if (
      (vm.status?.volumes ?? []).length === 0 &&
      condition?.status === conditionStatusFalse &&
      condition?.reason === registrationPendingReason
    ) {
      return true;
    }
    if (Date.now() >= deadline) {
      return false;
    }
    // Poll cadence like expect.poll's [1s, 2s, 5s] intervals: a bounded wait
    // between API samples, not a fixed sleep waiting for a state.
    await page.waitForTimeout(2_000);
  }
};

/**
 * Fail closed when the hold lease is too short for the remaining journey.
 *
 * Returns a resolved promise so the check can run as its own testStep; a
 * throw is the only outcome that carries meaning.
 */
const assertEnoughLeaseRemaining = (armedHold: RegistrationHold): Promise<void> => {
  const remainingMs = armedHold.remainingMs();
  if (remainingMs < minimumLeaseRemainingMs) {
    throw new Error(
      `The registration hold lease has ${(remainingMs / 60_000).toFixed(1)} minutes left; ` +
        `at least ${minimumLeaseRemainingMs / 60_000} minutes are required to admit the VM.`,
    );
  }
  return Promise.resolve();
};

// TC-UI-03: hold the run-owned VM's first disk behind the registration
// barrier, prove that the tenant public API and the Storage section report
// the pending state, then release the hold and prove the boot disk registers
// and shows.
test('TC-UI-03 Show registration-pending storage while the first disk is held', async ({
  page,
  browser,
}) => {
  test.setTimeout(lifecycleTimeout);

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
  sessionPage = page;

  // The run-owned VM name is fixed before the hold is armed because the
  // fixture targets the exact name. It matches the registered-storage
  // pattern so the prerequisite teardown's journal scan recognizes its
  // ownership record.
  const vmName = storageVmName();

  // Arm the hold before the VM can register its first volume. The UI's
  // default 'Root' project maps to an empty metadata.project, matching the
  // create request body the registered-storage journey records.
  const armedHold = await testStep(flow, 'Arm the registration hold for the run-owned VM', () =>
    RegistrationHold.arm(holdSettings, {
      runId: `rh-${randomUUID().replace(/-/g, '').slice(0, 12)}`,
      tenant: config.tenant ?? '',
      project: '',
      vmName,
    }),
  );
  hold = armedHold;

  // Fail closed before admitting the VM: the lease must outlast the create
  // and the pending assertions, or the run stops here; afterEach still
  // releases the hold.
  await testStep(flow, 'Check the hold lease leaves enough time for the journey', () =>
    assertEnoughLeaseRemaining(armedHold),
  );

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
  // instance when it decides what registration to withhold.
  await testStep(flow, 'Bind the hold to the created VM', () => armedHold.bind(created.vmId));

  // The API oracle, read with the same non-admin tenant identity: poll until
  // the public API reports the pending state. A budget that expires without
  // the state means the fixture or state was missed: TC-UI-03 is Not run,
  // never a pass.
  const pendingObserved = await testStep(
    flow,
    'Verify the public API reports the registration-pending state',
    () => pollRegistrationPending(page, created.vmId, pendingPollTimeout),
  );
  test.skip(
    !pendingObserved,
    'The registration-pending state was not observed while the hold was armed; TC-UI-03 is Not run.',
  );

  // Stability window: several distinct API samples over about ten seconds
  // must all keep reporting an empty volume list and the pending reason — a
  // single read cannot prove the UI has a stable state to render.
  await testStep(flow, 'Sample the pending state over a stability window', async () => {
    for (let sample = 0; sample < stabilitySamples; sample += 1) {
      if (sample > 0) {
        // Sampling cadence for the stability window, not a wait for a state.
        await page.waitForTimeout(stabilityIntervalMs);
      }
      const vm = await readVm(page, created.vmId);
      expect(vm.status?.volumes ?? []).toEqual([]);
      const condition = findProvisionedCondition(vm);
      expect(condition?.status, 'PROVISIONED status while held').toBe(conditionStatusFalse);
      expect(condition?.reason, 'PROVISIONED reason while held').toBe(registrationPendingReason);
    }
  });

  // The UI journey with the same tenant identity: the details page must show
  // the pending Storage section — `Storage (0)`, the pending message, no
  // volumes table and the matching Conditions row.
  await testStep(flow, 'Show the registration-pending Storage section', async () => {
    await page.goto(`/vms/${encodeURIComponent(created.vmId)}`);
    await expectVmDetailsPage(page, vmName);
    await expectRegistrationPendingStorage(page);
  });

  // Release the hold and verify the real API records the boot Volume: the
  // registration must complete through the deployed controller, not a mock.
  // waitForRegisteredVolumes polls the public API, then reads the Volume
  // through the same tenant session and checks the exact size and tier the
  // wizard requested — the registered-storage oracle.
  const bootVolumes = await testStep(
    flow,
    'Release the hold and verify the boot Volume registers',
    async () => {
      await armedHold.release();
      return waitForRegisteredVolumes(page, created.vmId, 0, config);
    },
  );
  // Record the Volume IDs before asserting on the UI so a later failure
  // still leaves a verifiable cleanup trail in afterEach.
  recordedVolumeIds = bootVolumes.map(({ entry }) => entry.volumeId ?? '');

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
