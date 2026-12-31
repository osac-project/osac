/**
 * Lifecycle of one registration-hold storage journey (OSAC-9419): the
 * pending-state API oracle, the lease guards that keep the journey's
 * promises inside the fixture's lease, and the cohesive teardown that
 * releases the hold, deletes the run-owned VM, proves no Volume remains, and
 * only then removes the fixture.
 *
 * The spec keeps one explicit run state (RegistrationHoldRun), stays
 * declarative, and delegates every state change here; every action below is
 * a named testStep so the report reads like the manual procedure. Two rules
 * shape the teardown:
 *
 * - Volume absence is proven twice, and empty recorded IDs prove nothing on
 *   their own: a failure after release can register a Volume the journey
 *   never recorded. The run-owned tenant's whole Volume inventory — a
 *   tenant/project-scoped public List with a validated payload — must be
 *   empty, and every Volume ID this run observed must be confirmed
 *   not_found. An unreadable, inconsistent or truncated list is an error,
 *   never an empty tenant. The oracle only waits and journals; it never
 *   deletes anything. The fixture is removed only after both proofs.
 * - A fixture whose rollback never completed stays for an operator: its
 *   journal names what may still be armed, so the tenant is retained and
 *   nothing is removed as if the run had been healthy.
 */

import { type Page, expect } from '@playwright/test';

import {
  type HoldTarget,
  RegistrationHold,
  RegistrationHoldArmUnresolved,
  type RegistrationHoldSettings,
} from './registration_hold';
import { parseConnectObject, waitForVerifiedAbsence } from './storage_api';
import { journalPath, writeJournal } from './storage_journal';
import { finishOwnedTenants } from './storage_session';
import { type RegisteredVolumeRow } from './storage_ui';
import { type StorageVmConfig, waitForRegisteredVolumes } from './storage_vm_flow';
import {
  type ComputeConditionRecord,
  type ComputeRecord,
  finishOwnedVms,
  readVm,
  volumeApi,
} from './storage_vm_ownership';
import { connectRequest } from '../../../../../libs/test-utils/src/general/connect';
import { logProgress, testStep } from '../../../../../libs/test-utils/src/general/test_progress';

/**
 * Explicit per-attempt state for one registration-hold journey. The spec
 * creates it, the helpers below update it, and finishRegistrationHoldRun
 * drains it in afterEach — the spec never touches teardown mechanics.
 */
export interface RegistrationHoldRun {
  /** The armed hold; undefined until a successful arm. */
  hold: RegistrationHold | undefined;
  /** The tenant session page every public API read in teardown uses. */
  sessionPage: Page | undefined;
  /** Volume IDs observed by the journey or its teardown, journaled as observed. */
  observedVolumeIds: string[];
  /** Path of the durable Volume journal; set with the first observation. */
  volumeJournal: string | undefined;
  /** Set when arm failed and the fixture rollback did not complete. */
  unresolvedRollback: RegistrationHoldArmUnresolved | undefined;
  /**
   * Set when a durable Volume-journal write failed: the observed IDs stay in
   * memory so the per-ID absence check still covers them, but teardown must
   * retain the fixture and tenant because the recovery record is missing.
   */
  journalWriteFailed: boolean;
}

/** Fresh run state for one journey attempt. */
export const createRegistrationHoldRun = (page: Page): RegistrationHoldRun => ({
  hold: undefined,
  sessionPage: page,
  observedVolumeIds: [],
  volumeJournal: undefined,
  unresolvedRollback: undefined,
  journalWriteFailed: false,
});

/**
 * The run's tenant session page, or a fail-closed error: without it the
 * teardown cannot read the public API, and absence must never be assumed.
 */
const requireSessionPage = (run: RegistrationHoldRun): Page => {
  if (!run.sessionPage) {
    throw new Error(
      'The tenant session page is unavailable; the registration-hold run cannot verify cleanup.',
    );
  }
  return run.sessionPage;
};

/**
 * Arm the hold as a reported step and remember it in the run state, so
 * afterEach always releases it. An arm whose rollback did not complete is
 * recorded as unresolved: the teardown then refuses to clean up anything
 * else and retains the tenant, because the fixture journal needs an
 * operator.
 */
export const armRegistrationHold = async (
  run: RegistrationHoldRun,
  flow: string,
  settings: RegistrationHoldSettings,
  target: HoldTarget,
): Promise<RegistrationHold> => {
  try {
    const hold = await testStep(flow, 'Arm the registration hold for the run-owned VM', () =>
      RegistrationHold.arm(settings, target),
    );
    run.hold = hold;
    return hold;
  } catch (error) {
    if (error instanceof RegistrationHoldArmUnresolved) {
      run.unresolvedRollback = error;
    }
    throw error;
  }
};

// Phase budgets inside the lease, from the journey's own worst-case
// arithmetic. Admission (UI create 180 s + bind 60 s) must fit before the
// VM is created; the pending observation (bounded poll 180 s + stability
// window 10 s + pending-UI checks 60 s + delete-dialog checks 30 s, plus
// slack) must fit before the oracle starts. Both guards re-check the
// remaining lease so the run refuses to race the hold's expiry instead of
// promising a state it cannot hold long enough; a guard failure is a hard
// error, never a skip.
const admissionBudgetMs = 240_000;
const pendingObservationBudgetMs = 300_000;

/** Fail closed when the lease cannot cover creating and binding the VM. */
export const assertLeaseCoversAdmission = async (
  hold: RegistrationHold,
  flow: string,
): Promise<void> => {
  await testStep(flow, 'Check the hold lease leaves enough time to create the VM', () =>
    assertLeaseRemaining(hold, admissionBudgetMs, 'create and bind the VM'),
  );
};

/** Fail closed when the lease cannot cover observing the pending state. */
export const assertLeaseCoversPendingObservation = async (
  hold: RegistrationHold,
  flow: string,
): Promise<void> => {
  await testStep(flow, 'Check the hold lease leaves enough time to observe the pending state', () =>
    assertLeaseRemaining(hold, pendingObservationBudgetMs, 'observe the pending state'),
  );
};

/**
 * The guard behind both lease checks: a resolved promise when enough lease
 * remains, a clear error otherwise. The remaining lease is re-read here, at
 * the moment of the promise, so an earlier phase's overruns cannot make an
 * stale admission look safe.
 */
const assertLeaseRemaining = (
  hold: RegistrationHold,
  budgetMs: number,
  phase: string,
): Promise<void> => {
  const remainingMs = hold.remainingMs();
  if (remainingMs < budgetMs) {
    throw new Error(
      `The registration hold lease has ${(remainingMs / 60_000).toFixed(1)} minutes left; ` +
        `at least ${budgetMs / 60_000} minutes are required to ${phase}.`,
    );
  }
  return Promise.resolve();
};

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

// The fixture publishes pending before workload creation. Allow reconciliation
// to bind the newly created public VM and publish that condition.
const pendingPollTimeout = 180_000;
// Stability window: several distinct API samples over 10 s (6 samples with a
// 2 s cadence span exactly ten seconds) must all keep reporting the pending
// state; one lucky read is not evidence of a state the UI can render.
const stabilitySamples = 6;
const stabilityIntervalMs = 2_000;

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
 * Observe the pending state through the public API as a reported step.
 * Returns whether the state was observed; a miss is the caller's signal to
 * report TC-UI-03 as Not run, never a pass.
 */
export const observeRegistrationPending = async (
  run: RegistrationHoldRun,
  flow: string,
  vmId: string,
): Promise<boolean> => {
  const page = requireSessionPage(run);
  return testStep(flow, 'Verify the public API reports the registration-pending state', () =>
    pollRegistrationPending(page, vmId, pendingPollTimeout),
  );
};

/**
 * Sample the pending state over a stability window as a reported step:
 * several distinct API samples over about ten seconds must all keep
 * reporting an empty volume list and the pending reason — a single read
 * cannot prove the UI has a stable state to render.
 */
export const samplePendingStability = async (
  run: RegistrationHoldRun,
  flow: string,
  vmId: string,
): Promise<void> => {
  const page = requireSessionPage(run);
  await testStep(flow, 'Sample the pending state over a stability window', async () => {
    for (let sample = 0; sample < stabilitySamples; sample += 1) {
      if (sample > 0) {
        // Sampling cadence for the stability window, not a wait for a state.
        await page.waitForTimeout(stabilityIntervalMs);
      }
      const vm = await readVm(page, vmId);
      expect(vm.status?.volumes ?? []).toEqual([]);
      const condition = findProvisionedCondition(vm);
      expect(condition?.status, 'PROVISIONED status while held').toBe(conditionStatusFalse);
      expect(condition?.reason, 'PROVISIONED reason while held').toBe(registrationPendingReason);
    }
  });
};

/**
 * Durable-journal the Volume IDs this run has observed, as soon as they are
 * observed: an interrupted run must leave a record naming exactly which
 * Volumes may exist. The first write refuses an existing file so a reused
 * run directory is surfaced; later writes replace the journal atomically.
 * On a successful write the in-memory state follows it. On a failed write
 * the observed IDs are still kept in memory (so the per-ID absence check
 * covers them) and `journalWriteFailed` is set, which makes teardown retain
 * the fixture and tenant for manual recovery.
 *
 * The file deliberately does not end in `-ownership.json`: the prerequisite
 * teardown's journal sweep (storage_prerequisites.ts) treats every
 * non-tenant file with that suffix as a VM journal requiring
 * state === 'deleted', and this record is not a VM journal.
 */
export const recordObservedVolumeIds = async (
  run: RegistrationHoldRun,
  vmName: string,
  volumeIds: string[],
): Promise<void> => {
  const journalTarget = run.volumeJournal ?? journalPath(`${vmName}-volumes.json`);
  const firstWrite = !run.volumeJournal;
  const merged = [...new Set([...run.observedVolumeIds, ...volumeIds])];
  try {
    await writeJournal(journalTarget, JSON.stringify({ vmName, volumeIds: merged }), firstWrite);
  } catch (error) {
    // The durable write failed: keep the observed IDs in memory so the
    // per-ID absence check still covers them, and mark the failure so
    // teardown retains the fixture and tenant — a missing recovery record
    // is an integrity incident, never a silent pass.
    run.observedVolumeIds = merged;
    run.journalWriteFailed = true;
    throw error;
  }
  run.volumeJournal = journalTarget;
  run.observedVolumeIds = merged;
};

/**
 * Release the hold and verify through the public API that the real
 * controller registered the boot Volume, as two reported steps. The
 * registration must complete through the deployed controller, not a mock;
 * waitForRegisteredVolumes is the registered-storage oracle, so the size and
 * tier checks match the wizard's choices exactly. The observed ID(s) are
 * journaled inside the oracle, the moment they are read and before any
 * validation can fail, so a later size or tier assertion failure still
 * leaves a verifiable cleanup trail.
 */
export const releaseHoldAndRecordBootVolume = async (
  run: RegistrationHoldRun,
  flow: string,
  vmName: string,
  vmId: string,
  config: StorageVmConfig,
): Promise<RegisteredVolumeRow[]> => {
  const hold = run.hold;
  if (!hold) {
    throw new Error('The registration hold is not armed.');
  }
  const page = requireSessionPage(run);
  await testStep(flow, 'Release the registration hold', () => hold.release());
  const volumes = await testStep(flow, 'Verify the boot Volume registers', () =>
    // The merged fixture gates before workload creation, not just the Volume
    // write: allow the normal 300s VM startup plus 180s registration budget.
    waitForRegisteredVolumes(page, vmId, 0, config, 480_000, (ids) =>
      recordObservedVolumeIds(run, vmName, ids),
    ),
  );
  return volumes;
};

/**
 * The Volume-inventory scope: the whole single-use tenant/project this run
 * owns, not a per-VM subset. The public List has no per-VM filter, and the
 * tenant is freshly provisioned for this run alone, so every Volume in the
 * scope is this run's. `journalVmName` only names the durable journal; it
 * does not narrow the scope.
 */
export interface TenantVolumeScope {
  tenant: string;
  project: string;
  journalVmName: string;
}

// The inventory read is one page: the single-use tenant holds at most the
// one boot-only VM's Volumes, so a page of 100 cannot truncate honestly; a
// total beyond it is a deployment anomaly and fails closed instead of
// proving absence with an unread list.
const inventoryLimit = 100;
const volumeAbsencePollTimeout = 180_000;

/**
 * Read the whole Volume inventory of the run-owned tenant/project through
 * the same tenant session the UI uses. The payload is validated against the
 * proxy's actual serialization: the deployment's UI proxy transcodes through
 * connectrpc.com/vanguard v0.4.0 (proxy/bridge/connectjson.go), whose
 * default JSON codec marshals with protojson EmitUnpopulated, so a
 * successful List response always carries `size`, `total` and `items`.
 * A missing or wrongly-typed field, a non-integer or negative count, a
 * `size` that disagrees with `items`, a `total` outside `0..items.length`,
 * or an item without a non-empty string id is therefore a contract
 * violation and fails closed — an unreadable, inconsistent or truncated
 * list is never proof of an empty tenant. Returns the IDs it found; it never
 * deletes or mutates anything.
 */
export const readTenantVolumeInventory = async (
  page: Page,
  scope: TenantVolumeScope,
): Promise<string[]> => {
  const response = await connectRequest(
    page,
    `${volumeApi}/List`,
    {
      filter:
        `this.metadata.tenant == ${JSON.stringify(scope.tenant)} && ` +
        `this.metadata.project == ${JSON.stringify(scope.project)}`,
      limit: inventoryLimit,
    },
    30_000,
  );
  if (response.status !== 200) {
    throw new Error(`The tenant Volume inventory returned HTTP ${response.status}.`);
  }
  // parseConnectObject requires an object body; the field checks below make
  // the page's shape a contract instead of a hope. Error objects, partial
  // objects and non-object bodies all fail here. isCount rejects missing,
  // wrongly typed, non-integer and negative counts.
  const isCount = (value: unknown): value is number =>
    Number.isInteger(value) && (value as number) >= 0;
  const { items, size, total } = parseConnectObject(response.body);
  if (
    !Array.isArray(items) ||
    !isCount(size) ||
    !isCount(total) ||
    size !== items.length ||
    total < items.length
  ) {
    throw new Error('The tenant Volume inventory returned an inconsistent payload.');
  }
  if (total > items.length) {
    throw new Error('The tenant Volume inventory was truncated; absence cannot be verified.');
  }
  const ids = items.map((item) => (item as { id?: unknown } | null)?.id);
  if (ids.some((id) => typeof id !== 'string' || id === '')) {
    throw new Error('The tenant Volume inventory returned an item without an ID.');
  }
  return ids as string[];
};

/**
 * Confirm no Volume remains in the run-owned tenant/project: wait until the
 * whole inventory is empty and every observed ID is confirmed not_found.
 * The oracle only waits and journals — deleting Volumes is the controller's
 * cascade through VM deletion, never this code. Any Volume the inventory
 * discovers is journaled as soon as it is seen, so an interrupted
 * verification still names exactly what may exist. A missing session page
 * fails closed: without the tenant session the inventory cannot be read,
 * and absence must never be assumed. The poll options exist for the helper
 * tests, which shorten the cadence.
 */
export const confirmTenantVolumesAbsent = async (
  run: RegistrationHoldRun,
  scope: TenantVolumeScope,
  options: { pollTimeoutMs?: number; intervalMs?: number; absenceTimeoutMs?: number } = {},
): Promise<void> => {
  const page = requireSessionPage(run);
  const deadline = Date.now() + (options.pollTimeoutMs ?? volumeAbsencePollTimeout);
  const intervalMs = options.intervalMs ?? 2_000;
  // Poll the tenant-scoped inventory: the VM's deletion cascades its
  // Volumes, so a lingering entry is transient until the budget expires.
  let lastFailure: Error | undefined;
  for (;;) {
    // Only the inventory read is retried. A journal-write failure must
    // propagate to finishRegistrationHoldRun, which retains the fixture
    // and tenant — swallowing it here would let an empty later List
    // resolve cleanup without a durable record or the per-ID absence
    // check.
    let inventory: string[] | undefined;
    try {
      inventory = await readTenantVolumeInventory(page, scope);
    } catch (error) {
      // A payload or read failure is not progress either; remember it and
      // retry until the budget is spent, then fail closed.
      lastFailure = error as Error;
    }

    if (inventory) {
      if (inventory.length === 0) {
        break;
      }
      // Durable-journal the discovered IDs before retrying: they are the
      // recovery trail if this wait never completes.
      await recordObservedVolumeIds(run, scope.journalVmName, inventory);
      lastFailure = new Error(`The run-owned tenant still holds ${inventory.length} Volume(s).`);
    }

    if (Date.now() >= deadline) {
      throw lastFailure ?? new Error('The run-owned Volume inventory could not be verified.');
    }
    await page.waitForTimeout(intervalMs);
  }
  // The inventory is empty; every ID this run observed must also be
  // individually confirmed absent, so a broken List cannot hide a Volume.
  for (const volumeId of run.observedVolumeIds) {
    await waitForVerifiedAbsence(
      page,
      `${volumeApi}/Get`,
      volumeId,
      'Volume',
      options.absenceTimeoutMs ?? volumeAbsencePollTimeout,
    );
  }
};

/**
 * Tear down one registration-hold run, in the order the fixture contract
 * requires: release the hold so the cluster stops withholding the disk,
 * delete each run-owned VM by recorded identity and confirm its absence,
 * confirm no Volume remains in it (the tenant-wide inventory plus every
 * observed ID), and only then remove the hold fixture and the tenant.
 *
 * Every action is a named step, so the report reads like the manual
 * teardown. Any failure is collected and retains the tenant (and the hold,
 * when its removal was not reached); a fixture whose rollback never
 * completed is reported as unresolved and nothing is removed. Cleanup never
 * guesses at an uncertain outcome — it fails the run with an aggregate
 * error instead.
 */
export const finishRegistrationHoldRun = async (
  run: RegistrationHoldRun,
  flow: string,
): Promise<void> => {
  const errors: unknown[] = [];
  // Run one named teardown step, collecting its failure so the phases after
  // it still run: VM cleanup is attempted even when release failed, and the
  // tenant phase always runs (retaining resources after any uncertainty).
  const attempt = async (stepName: string, action: () => Promise<void>): Promise<void> => {
    try {
      await testStep(flow, stepName, action);
    } catch (error) {
      errors.push(error);
    }
  };

  // An unresolved fixture rollback leaves objects only its journal can
  // name: nothing may be cleaned up as if the run had been healthy, and the
  // tenant must stay for the operator. The arm failure already failed the
  // test; recording it here keeps the retention explicit in the teardown.
  if (run.unresolvedRollback) {
    errors.push(run.unresolvedRollback);
  } else {
    // (a) The hold is always released, even after a skip or an assertion
    // failure; release is idempotent and safe to call again.
    if (run.hold) {
      const hold = run.hold;
      await attempt('Release the registration hold', () => hold.release());
    }

    // (b) Delete each run-owned VM newest-first by its recorded identity;
    // finishOwnedVms re-verifies ownership and confirms the VM itself is
    // absent from the public API.
    const vmErrors: unknown[] = [];
    const finishedVms = await finishOwnedVms(flow, vmErrors);
    errors.push(...vmErrors);
    const vmsDeleted = vmErrors.length === 0;
    const scopes: TenantVolumeScope[] = [];
    for (const record of finishedVms) {
      // The Volume oracle's scope is the whole single-use tenant/project the
      // server recorded for the VM, never what the wizard displayed. One
      // scope per distinct tenant/project is enough: every Volume in it is
      // this run's.
      if (record.vmId && record.tenant && record.project !== undefined) {
        const scope = {
          tenant: record.tenant,
          project: record.project,
          journalVmName: record.vmName,
        };
        if (
          !scopes.some(
            (existing) => existing.tenant === scope.tenant && existing.project === scope.project,
          )
        ) {
          scopes.push(scope);
        }
      }
    }

    // (c) Prove no Volume remains. Empty recorded IDs alone prove nothing:
    // a failure after release can register a Volume the journey never
    // recorded, which only the tenant-wide inventory reveals. A missing
    // session page with observed Volumes can never be verified absent, so
    // it fails closed instead of silently skipping the check.
    let volumesConfirmed = vmsDeleted;
    if (!run.sessionPage && run.observedVolumeIds.length > 0) {
      volumesConfirmed = false;
      errors.push(
        new Error(
          'The tenant session page is unavailable although Volumes were observed; their absence cannot be verified.',
        ),
      );
    }
    if (vmsDeleted) {
      for (const scope of scopes) {
        try {
          await testStep(
            flow,
            `Confirm no Volume remains in the run-owned tenant "${scope.tenant}"`,
            () => confirmTenantVolumesAbsent(run, scope),
          );
        } catch (error) {
          volumesConfirmed = false;
          errors.push(error);
        }
      }
    }

    // (d) The fixture is removed only after every owned VM and Volume is
    // verified absent and the durable journal is intact; otherwise the
    // journal is printed and the fixture stays for recovery. A failed
    // journal write also keeps the fixture: the recovery record is missing,
    // so an operator must inspect what was observed.
    if (run.hold) {
      if (vmsDeleted && volumesConfirmed && !run.journalWriteFailed) {
        const hold = run.hold;
        await attempt('Remove the registration-hold fixture', () =>
          hold.cleanup({ vmAndVolumesAbsent: true }),
        );
      } else {
        logProgress(flow, `hold retained for recovery: ${run.hold.journalPath}`);
      }
    }
  }

  // A failed durable journal write must retain the tenant as well: the
  // observed Volume IDs have no recovery record, so deleting the tenant
  // would destroy the evidence. Pushing this error also surfaces the
  // incident in the aggregate teardown failure.
  if (run.journalWriteFailed) {
    errors.push(
      new Error(
        'The durable Volume journal write failed during the run; the fixture and tenant are retained for manual recovery.',
      ),
    );
  }

  // (e) Tenant cleanup as in the registered-storage suite: retained
  // whenever anything above is uncertain, with the recovery journal printed.
  await finishOwnedTenants(flow, errors);

  if (errors.length) {
    throw new AggregateError(errors, 'One or more registration-hold cleanup operations failed.');
  }
};
