/**
 * Run-owned identity for a VM the storage suite creates.
 *
 * The ownership journal is written before the create request is sent and
 * after every state change, so an interrupted test always leaves a record
 * naming exactly what may be cleaned up — cleanup deletes only what this
 * run recorded, never a same-named resource from another run. Deletion is
 * guarded: an uncertain creation outcome fails loudly for manual
 * inspection, the VM is opened by its ID (never by name), and only a
 * verified not_found records a deletion. finishOwnedVms is the single owner
 * of the VM teardown: afterEach drains the registry through it,
 * newest-first, collecting failures instead of throwing.
 *
 * Consumed by storage.vm.spec.ts, storage_vm_flow.ts and storage_isolation.ts;
 * the lookup and guarded delete are pinned by
 * helper-tests/storage-vm-cleanup.helper.spec.ts.
 */

import { type Page, expect } from '@playwright/test';

import { assertVerifiedNotFound, parseConnectObject } from './storage_api';
import { journalPath, writeJournal } from './storage_journal';
import { connectPost, connectRequest } from '../../../../../libs/test-utils/src/general/connect';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';
import {
  deleteVm,
  expectVmDetailsPage,
  isVmDeleting,
} from '../../../../../libs/test-utils/src/vms.page';

/** One run-owned VM as cleanup sees it: identity plus its journal state. */
export interface VmOwnership {
  page: Page;
  vmName: string;
  /** The VM ID once the create response arrived. */
  vmId?: string;
  /** The tenant the create response reported; verified before cleanup. */
  tenant?: string;
  expectedTenant?: string;
  project?: string;
  path: string;
  /** True once the create request was sent and its outcome is uncertain. */
  submitted: boolean;
  state: 'create-pending' | 'created' | 'deleted';
}

/** One public condition; enum fields carry their Connect JSON name strings. */
export interface ComputeConditionRecord {
  type?: string;
  status?: string;
  reason?: string;
}

/** The parts of a ComputeInstance the suite reads from the tenant public API. */
export interface ComputeRecord {
  id?: string;
  metadata?: { name?: string; tenant?: string; project?: string };
  status?: {
    volumes?: { diskKey?: string; volumeId?: string }[];
    conditions?: ComputeConditionRecord[];
  };
}

/** The parts of a Volume the suite reads: its name, size and storage tier. */
export interface VolumeRecord {
  id?: string;
  metadata?: { name?: string };
  spec?: { sizeGib?: string; storageTier?: string };
}

/** Tenant public API service path for ComputeInstances (VMs). */
export const computeApi = '/api/fulfillment/osac.public.v1.ComputeInstances';
/** Tenant public API service path for Volumes (registered disks). */
export const volumeApi = '/api/fulfillment/osac.public.v1.Volumes';
/** The VM Create call the wizard's submit button sends. */
export const createPath = `${computeApi}/Create`;

// All VMs this run has created, in creation order. afterEach drains this and
// deletes newest-first, so a partially-created set unwinds in reverse.
const registry: VmOwnership[] = [];

/** Register a VM this run is about to create and return its ownership record. */
export const createVmOwnership = (
  page: Page,
  vmName: string,
  expectedTenant?: string,
): VmOwnership => {
  const owned: VmOwnership = {
    page,
    vmName,
    expectedTenant,
    path: journalPath(`${vmName}-ownership.json`),
    submitted: false,
    state: 'create-pending',
  };
  registry.push(owned);
  return owned;
};

/** Drain the registry so afterEach deletes each VM exactly once, newest first. */
export const takeVmOwnerships = (): VmOwnership[] => {
  const records = [...registry].reverse();
  registry.length = 0;
  return records;
};

/**
 * Persist an ownership state. The journal is the source of truth for cleanup,
 * so the in-memory record is only updated once the write has landed: a failed
 * write must leave the record at its previous state, and cleanup retries
 * rather than skipping a VM the journal still holds as created.
 */
export const recordVm = async (
  record: VmOwnership,
  state: 'create-pending' | 'created' | 'deleted',
  initial = false,
): Promise<void> => {
  const { vmName, vmId, tenant, expectedTenant, project } = record;
  await writeJournal(
    record.path,
    JSON.stringify({ vmName, vmId, tenant, expectedTenant, project, state }),
    initial,
  );
  record.state = state;
};

/**
 * Get the VM through the tenant session, or undefined when the API verifies it
 * is gone. Absence must be a confirmed not_found response — any other failure
 * propagates so cleanup never mistakes an error for a deletion.
 */
export const findVm = async (page: Page, id: string): Promise<ComputeRecord | undefined> => {
  const { status, body } = await connectRequest(page, `${computeApi}/Get`, { id }, 30_000);
  if (status === 404) {
    // A 404 proves absence only when it carries a not_found code and no object.
    assertVerifiedNotFound(body, 'VM');
    return undefined;
  }
  if (status !== 200) {
    throw new Error(`VM Get returned HTTP ${status}.`);
  }
  const { object } = parseConnectObject(body) as { object?: ComputeRecord };
  if (!object || object.id !== id) {
    throw new Error('The tenant public API did not return the requested VM.');
  }
  return object;
};

/** Like findVm, but a missing VM is an error: use it when the VM must exist. */
export const readVm = async (page: Page, id: string): Promise<ComputeRecord> => {
  const vm = await findVm(page, id);
  if (!vm) {
    throw new Error('The tenant public API did not return the requested VM.');
  }
  return vm;
};

/**
 * Read a Volume through the tenant session and require it to be exactly the
 * requested one, with its spec present. These records are the oracle the
 * Storage-section assertions compare the UI against, so a mismatched or
 * incomplete record is an error — never a soft skip. Like readVm, a missing
 * Volume is an error: absence is only ever decided by findVm's verified
 * not_found path, never here.
 */
export const readVolume = async (page: Page, id: string): Promise<VolumeRecord> => {
  const result = await connectPost<{ object?: VolumeRecord }>(page, `${volumeApi}/Get`, { id });
  if (result.object?.id !== id || !result.object.spec) {
    throw new Error('The tenant public API did not return the registered Volume.');
  }
  return result.object;
};

/**
 * Poll the tenant public API until it verifies the VM is gone: only a
 * confirmed not_found counts as absence (see findVm); any other answer
 * fails the poll. Deleting is asynchronous, so a deletion may be recorded
 * as complete only after this returns.
 */
export const confirmVmAbsent = async (page: Page, vmId: string): Promise<void> => {
  await expect
    .poll(async () => ((await findVm(page, vmId)) === undefined ? 'absent' : 'present'), {
      timeout: 180_000,
      intervals: [1_000, 2_000, 5_000],
    })
    .toBe('absent');
};

/**
 * Delete a run-owned VM. A record whose creation outcome is uncertain keeps
 * its journal and fails cleanup for manual inspection; a VM the scenario
 * already deleted is confirmed absent and recorded as deleted so a stale
 * journal never blocks cleanup.
 */
export const deleteOwnedVm = async (record: VmOwnership): Promise<void> => {
  const { page } = record;
  // Guard 1: the create request was sent but no response was observed. The
  // VM may or may not exist; only a human may decide, so fail loudly and
  // keep the journal for inspection.
  if (!record.vmId) {
    if (record.submitted) {
      throw new Error(`VM creation outcome is uncertain; inspect ${record.path} before cleanup.`);
    }
    // The create click never happened, so nothing was ever created.
    return;
  }
  // Guard 2: the scenario itself deleted this VM and recorded the completed
  // deletion; cleanup must not attempt it a second time.
  if (record.state === 'deleted') {
    return;
  }
  const { vmId, vmName, tenant, expectedTenant, project } = record;
  process.stderr.write(`VM cleanup record: ${record.path}\n`);
  // Guard 3: the journal must describe a fully known owner. An incomplete
  // record (no tenant, no project, or an unexpected tenant) is never
  // completed from guesses.
  if (!tenant || project === undefined || (expectedTenant && tenant !== expectedTenant)) {
    throw new Error('Created VM ownership metadata is incomplete; cleanup refused.');
  }
  // Guard 4: the VM may already be gone (scenario deleted it, or the journal
  // write after a completed deletion failed). A verified not_found counts as
  // deleted — record it and finish.
  const owned = await findVm(page, vmId);
  if (owned === undefined) {
    await recordVm(record, 'deleted');
    return;
  }
  // Guard 5: the VM that exists must be the one the journal recorded, or
  // cleanup would risk deleting someone else's resource.
  if (
    owned.metadata?.name !== vmName ||
    owned.metadata?.tenant !== tenant ||
    (owned.metadata?.project ?? '') !== project
  ) {
    throw new Error('Recorded VM identity did not match; cleanup refused.');
  }
  // All guards passed: open this exact VM by its ID (never by name).
  try {
    await page.goto(`/vms/${encodeURIComponent(vmId)}`);
    await expectVmDetailsPage(page, vmName);
  } catch (error) {
    // The VM can finish deleting between the lookup above and the details page
    // loading. Recheck the API: only a verified not_found counts as deleted. A
    // VM that is still present, or an API error, keeps failing cleanup so the
    // tenant is retained for recovery.
    if ((await findVm(page, vmId)) !== undefined) {
      throw error;
    }
    await recordVm(record, 'deleted');
    return;
  }
  // Delete through the same dialog a user would. Clicking Delete while the VM
  // is already Deleting waits for the disabled button until timeout, so skip
  // the click and wait for verified absence instead.
  if (!(await isVmDeleting(page))) {
    await deleteVm(page, vmName);
  }
  // Deletion is asynchronous; only a verified not_found from the API proves
  // it finished, so the journal is written last.
  await confirmVmAbsent(page, vmId);
  await recordVm(record, 'deleted');
};

/**
 * Drain the VM registry for afterEach: delete each run-owned VM
 * newest-first as a reported step, through the same guarded deleteOwnedVm
 * the scenario itself uses. A failure is collected into `errors` for the
 * caller to report — the record keeps its journal and its tenant is
 * retained — so this never throws. Returns the records whose cleanup
 * finished; a record whose create click never happened completes without
 * ever having created anything.
 */
export const finishOwnedVms = async (flow: string, errors: unknown[]): Promise<VmOwnership[]> => {
  const finished: VmOwnership[] = [];
  for (const record of takeVmOwnerships()) {
    try {
      await testStep(flow, `Delete the run-owned VM "${record.vmName}"`, () =>
        deleteOwnedVm(record),
      );
      finished.push(record);
    } catch (error) {
      errors.push(error);
    }
  }
  return finished;
};
