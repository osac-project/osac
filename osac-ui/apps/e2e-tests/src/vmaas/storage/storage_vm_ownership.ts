import { type Page, expect } from '@playwright/test';
import { randomUUID } from 'node:crypto';
import { rename, writeFile } from 'node:fs/promises';

import { connectRequest } from '../../../../../libs/test-utils/src/general/connect';
import {
  deleteVm,
  expectVmDetailsPage,
  isVmDeleting,
} from '../../../../../libs/test-utils/src/vms.page';

/**
 * Run-owned VM bookkeeping for the VM storage suite: the per-VM ownership
 * journal, the API-verified VM lookup, and the guarded cleanup that deletes
 * only the VM this run recorded. It lives outside the spec so these safety
 * rules can be regression-tested against mocked pages
 * (helper-tests/storage-vm-cleanup.helper.spec.ts).
 */

export const computeApi = '/api/fulfillment/osac.public.v1.ComputeInstances';

export interface ComputeRecord {
  id?: string;
  metadata?: { name?: string; tenant?: string; project?: string };
  status?: {
    volumes?: { diskKey?: string; volumeId?: string }[];
  };
}

/** What the journal records about one VM the run created, and who may delete it. */
export interface VmOwnership {
  page: Page;
  vmName: string;
  vmId?: string;
  tenant?: string;
  expectedTenant?: string;
  project?: string;
  path: string;
  submitted: boolean;
  state?: 'create-pending' | 'created' | 'deleted';
}

/**
 * Parse a Connect JSON body and require an object. A `null`, array or scalar
 * body is an error, so it can never be mistaken for a VM or for an absence.
 */
const parseConnectObject = (body: string): Record<string, unknown> => {
  const parsed: unknown = JSON.parse(body);
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    throw new Error('The tenant public API returned an unexpected response body.');
  }
  return parsed as Record<string, unknown>;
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
    const parsed = parseConnectObject(body);
    if (parsed.code !== 'not_found' || 'object' in parsed) {
      throw new Error('VM absence could not be verified.');
    }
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
 * Persist the VM's ownership state. `initial` creates the journal exclusively;
 * later writes replace it atomically, so a crash never leaves a torn record.
 */
export const recordVm = async (
  record: VmOwnership,
  state: 'create-pending' | 'created' | 'deleted',
  initial = false,
): Promise<void> => {
  const { vmName, vmId, tenant, expectedTenant, project } = record;
  const contents = JSON.stringify({ vmName, vmId, tenant, expectedTenant, project, state });
  if (initial) {
    await writeFile(record.path, contents, { mode: 0o600, flag: 'wx' });
  } else {
    const pending = `${record.path}.${randomUUID()}.pending`;
    await writeFile(pending, contents, { mode: 0o600, flag: 'wx' });
    await rename(pending, record.path);
  }
  // Update the in-memory state only after the journal reflects it. A failed
  // write must leave the record at its previous state, so cleanup retries
  // instead of skipping a VM the journal still holds as created.
  record.state = state;
};

/**
 * Delete the VM this run recorded, and record the deletion only once the API
 * verifies it is gone. Refuses to touch a VM whose identity differs from the
 * journal, and never deletes by name.
 */
export const deleteOwnedVm = async (record: VmOwnership): Promise<void> => {
  const { page } = record;
  if (!record.vmId) {
    if (record.submitted) {
      throw new Error(`VM creation outcome is uncertain; inspect ${record.path} before cleanup.`);
    }
    return;
  }
  if (record.state === 'deleted') {
    // The scenario itself deleted this VM and confirmed its absence; the
    // journal already records the completed deletion.
    return;
  }
  const { vmId, vmName, tenant, expectedTenant, project } = record;
  process.stderr.write(`VM cleanup record: ${record.path}\n`);
  if (!tenant || project === undefined || (expectedTenant && tenant !== expectedTenant)) {
    throw new Error('Created VM ownership metadata is incomplete; cleanup refused.');
  }
  const owned = await findVm(page, vmId);
  if (owned === undefined) {
    // The scenario already completed this deletion but never recorded it, so
    // the journal still holds the VM as created. Record the completed state
    // now and let cleanup finish instead of failing on the missing VM.
    await recordVm(record, 'deleted');
    return;
  }
  if (
    owned.metadata?.name !== vmName ||
    owned.metadata?.tenant !== tenant ||
    (owned.metadata?.project ?? '') !== project
  ) {
    throw new Error('Recorded VM identity did not match; cleanup refused.');
  }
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
  // Clicking Delete while the VM is already Deleting waits for the disabled
  // button until timeout. Wait for verified absence instead.
  if (!(await isVmDeleting(page))) {
    await deleteVm(page, vmName);
  }
  // Deletion is asynchronous; only a verified not_found proves it finished, so
  // the journal is written last.
  await expect
    .poll(async () => ((await findVm(page, vmId)) === undefined ? 'absent' : 'present'), {
      timeout: 180_000,
      intervals: [1_000, 2_000, 5_000],
    })
    .toBe('absent');
  await recordVm(record, 'deleted');
};
