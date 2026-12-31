/**
 * Run-owned storage prerequisites: the instance type, disk image and catalog
 * item the storage suite's VMs are launched from, plus the journal that
 * makes their cleanup verifiable.
 *
 * Everything is scoped to the run's directory (OSAC_STORAGE_E2E_RUN_DIR)
 * and names carry the run token, so two runs can never adopt or delete each
 * other's resources. The suite runs even when the provider admin cannot
 * read the private API: the first listing failure is journaled as "blocked"
 * and every storage test then skips with an explanation, instead of failing
 * halfway through setup.
 *
 * Consumed by the storage-prerequisites create/delete specs (the dependency
 * projects for vmaas-storage); the blocked gate and the teardown journaling
 * are pinned by helper-tests/storage-prerequisites.helper.spec.ts.
 */

import { type Page } from '@playwright/test';
import { mkdir, readFile, readdir } from 'node:fs/promises';
import path from 'node:path';

import { waitForVerifiedAbsence } from './storage_api';
import { requireStoragePrerequisiteSettings } from './storage_env';
import { writeJournal } from './storage_journal';
import { connectPost } from '../../../../../libs/test-utils/src/general/connect';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';

interface Resource {
  id?: string;
  metadata?: { name?: string; tenant?: string; project?: string; creationTimestamp?: string };
  spec?: { provider?: string; backends?: { backendId?: string }[] };
  status?: { state?: string };
}

interface OwnedResource {
  service: string;
  name: string;
  state: 'create-pending' | 'created' | 'delete-pending' | 'deleted';
  id?: string;
  tenant?: string;
  project?: string;
  creationTimestamp?: string;
}

interface Journal {
  runToken: string;
  resources: OwnedResource[];
  blocked?: 'private-api-forbidden';
}

const publicApi = '/api/fulfillment/osac.public.v1';
const privateApi = '/api/fulfillment/osac.private.v1';

const requireSettings = requireStoragePrerequisiteSettings;

const journalPath = (directory: string) => path.join(directory, 'prerequisites.json');

/** Thrown when the deployment cannot serve the prerequisites; the suite skips. */
export class StoragePrerequisitesBlocked extends Error {}

/** The skip reason recorded when the provider admin cannot read storage config. */
export const storageBlockedReason =
  'Provider administrator cannot list private storage tiers or backends (HTTP 403).';

/** Persist the journal atomically (see storage_journal.ts for the guarantees). */
const save = async (directory: string, journal: Journal, initial = false): Promise<void> => {
  await writeJournal(journalPath(directory), JSON.stringify(journal), initial);
};

/**
 * Create one prerequisite. The journal entry is written before the Create
 * request (state create-pending) and again after the identity is verified
 * (state created), so a crash in between leaves a record that says the
 * resource may exist and must be inspected, never a silent gap.
 */
const createResource = async (
  page: Page,
  directory: string,
  journal: Journal,
  service: string,
  name: string,
  object: unknown,
): Promise<OwnedResource> => {
  const owned: OwnedResource = { service, name, state: 'create-pending' };
  journal.resources.push(owned);
  await save(directory, journal);
  const result = await connectPost<{ object?: Resource }>(page, `${service}/Create`, { object });
  const resource = result.object;
  if (resource?.id) {
    owned.id = resource.id;
    owned.tenant = resource.metadata?.tenant ?? '';
    owned.project = resource.metadata?.project ?? '';
    owned.creationTimestamp = resource.metadata?.creationTimestamp;
    owned.state = 'created';
    await save(directory, journal);
  }
  // The server's record must say exactly what this run asked for: the name
  // it was given, in the shared tenant and root project. Anything else means
  // the journal does not describe reality and cleanup needs a human.
  if (
    !owned.id ||
    !owned.creationTimestamp ||
    resource?.metadata?.name !== name ||
    owned.tenant !== 'shared' ||
    owned.project !== ''
  ) {
    throw new Error(
      'Created prerequisite identity could not be verified; cleanup requires review.',
    );
  }
  return owned;
};

/**
 * Create the run's instance type, disk image and catalog item, and publish
 * the catalog item. Throws StoragePrerequisitesBlocked (after journaling it)
 * when the provider admin cannot read the private API — the storage tests
 * treat that as a skip, not a failure.
 */
export const createStoragePrerequisites = async (page: Page): Promise<void> => {
  const config = requireSettings();
  // The run directory is created fresh per run; a surviving journal from an
  // earlier attempt makes the initial write fail loudly instead of being
  // silently overwritten.
  await mkdir(config.runDir, { mode: 0o700 });
  const journal: Journal = { runToken: config.runToken, resources: [] };
  await save(config.runDir, journal, true);
  process.stderr.write(`Storage prerequisite recovery record: ${journalPath(config.runDir)}\n`);

  await openAndLogin(page, '/', config.username, config.password, 'admin');

  // The catalog item needs the VM template's ID; exactly one ocp-virt-vm
  // template must exist or the item would be ambiguous.
  const templates = await connectPost<{ items?: Resource[] }>(
    page,
    `${publicApi}.ComputeInstanceTemplates/List`,
    { limit: 100 },
  );
  const template = (templates.items ?? []).filter((item) => item.metadata?.name === 'ocp-virt-vm');
  if (template.length !== 1 || !template[0].id) {
    throw new Error('The VM provisioning template is unavailable or ambiguous.');
  }

  // The private listing is the gate: a 403 here means this deployment's
  // provider admin cannot read storage configuration, so the whole suite
  // must skip. The blocked flag is journaled so every later test (and the
  // teardown) skips for the same recorded reason instead of re-probing.
  const listStorage = async (service: 'StorageTiers' | 'StorageBackends') => {
    const endpoint = `${privateApi}.${service}/List`;
    try {
      return await connectPost<{ items?: Resource[] }>(page, endpoint, { limit: 100 });
    } catch (error) {
      if (error instanceof Error && error.message === `${endpoint} returned HTTP 403`) {
        journal.blocked = 'private-api-forbidden';
        await save(config.runDir, journal);
        throw new StoragePrerequisitesBlocked(storageBlockedReason);
      }
      throw error;
    }
  };
  const tiers = await listStorage('StorageTiers');
  const backends = await listStorage('StorageBackends');

  // The configured tier must be active and backed by an LVMS backend — the
  // storage assertions assume volumes land on the cluster's local storage.
  const tier = (tiers.items ?? []).filter((item) => item.metadata?.name === config.tier);
  const lvmsIds = new Set(
    (backends.items ?? []).filter((item) => item.spec?.provider === 'lvms').map((item) => item.id),
  );
  if (
    tier.length !== 1 ||
    tier[0].status?.state !== 'STORAGE_TIER_STATE_ACTIVE' ||
    !tier[0].spec?.backends?.some(({ backendId }) => backendId && lvmsIds.has(backendId))
  ) {
    throw new Error('The configured tier is not an active LVMS tier.');
  }

  // Instance type first: small sizing, matching the CI-fit types from
  // OSAC-8800. The storage assertions are disk-focused, and the isolation
  // test runs two VMs concurrently, which must fit a 24 GiB CI node
  // alongside the stack.
  const instanceType = await createResource(
    page,
    config.runDir,
    journal,
    `${privateApi}.InstanceTypes`,
    config.instanceType,
    {
      metadata: { name: config.instanceType, tenant: 'shared' },
      spec: { description: 'Storage UI E2E fixture', vcpus: 2, memoryGib: 4 },
    },
  );
  // Disk image second: the catalog item references it, so it must exist first.
  const image = await createResource(
    page,
    config.runDir,
    journal,
    `${publicApi}.DiskImages`,
    config.image,
    {
      metadata: { name: config.image, tenant: 'shared' },
      spec: {
        sourceType: 'SOURCE_TYPE_REGISTRY',
        sourceRef: 'quay.io/containerdisks/fedora:41',
        guestOsFamily: 'GUEST_OS_FAMILY_LINUX',
        architecture: ['ARCHITECTURE_AMD64'],
      },
    },
  );
  // Catalog item last, wiring the image and type as editable defaults so the
  // wizard preselects them.
  const catalog = await createResource(
    page,
    config.runDir,
    journal,
    `${publicApi}.ComputeInstanceCatalogItems`,
    config.catalog,
    {
      metadata: { name: config.catalog, tenant: 'shared' },
      description: 'Storage UI E2E fixture',
      template: { id: template[0].id },
      fields: {
        diskImage: { editable: { defaultValue: { id: image.id, name: image.name } } },
        instanceType: {
          editable: { defaultValue: { id: instanceType.id, name: instanceType.name } },
        },
      },
    },
  );
  // A catalog item is invisible to tenants until published; publish through
  // the same API so no manual step is needed.
  await connectPost(page, `${catalog.service}/Update`, {
    object: { id: catalog.id, published: true },
    updateMask: 'published',
  });
};

/**
 * Refuse teardown while any run-owned workload journal is unfinished: a
 * pending tenant, an undeleted VM, or a user without its tenant all mean
 * recovery is still needed and the prerequisites must stay put.
 */
export const verifyNoOwnedWorkloads = async (directory: string): Promise<void> => {
  for (const file of await readdir(directory)) {
    if (!file.endsWith('-ownership.json')) {
      continue;
    }
    const record = JSON.parse(await readFile(path.join(directory, file), 'utf8')) as {
      state?: string;
      tenant?: unknown;
      tenantPending?: boolean;
      tenantDeleted?: boolean;
      secretPending?: boolean;
      user?: unknown;
    };
    // Tenant journals: nothing may be pending and the tenant must be gone,
    // with no user left behind it.
    if (file.endsWith('-tenant-ownership.json')) {
      if (
        record.tenantPending ||
        record.secretPending ||
        (record.tenant && !record.tenantDeleted) ||
        (!record.tenant && record.user)
      ) {
        throw new Error('Tenant cleanup is incomplete; prerequisites retained.');
      }
    } else if (record.state !== 'deleted') {
      // VM journals: every VM must have reached a verified deleted state.
      throw new Error('VM cleanup is incomplete; prerequisites retained.');
    }
  }
};

/** Check the run journal before skipping dependent tests or teardown. */
export const storagePrerequisitesBlocked = async (): Promise<boolean> => {
  const config = requireSettings();
  const journal = JSON.parse(await readFile(journalPath(config.runDir), 'utf8')) as Journal;
  // A journal from another run must never gate this one; refuse instead.
  if (journal.runToken !== config.runToken || !Array.isArray(journal.resources)) {
    throw new Error('Prerequisite journal belongs to another run; cleanup refused.');
  }
  if (journal.blocked !== 'private-api-forbidden') {
    return false;
  }
  // A blocked journal must be empty: resources alongside a blocked flag
  // mean the run half-provisioned and needs a human.
  if (journal.resources.length !== 0) {
    throw new Error('Blocked prerequisite journal contains resources; cleanup requires review.');
  }
  await verifyNoOwnedWorkloads(config.runDir);
  return true;
};

/**
 * Delete the run's prerequisites in reverse creation order. Each deletion is
 * journaled as delete-pending before the Delete request is sent and recorded
 * as deleted only after the same service verifies the resource is gone, so
 * an interrupted teardown always leaves a record naming exactly what may
 * remain — never a silent gap.
 */
export const deleteStoragePrerequisites = async (page: Page): Promise<void> => {
  const config = requireSettings();
  const journal = JSON.parse(await readFile(journalPath(config.runDir), 'utf8')) as Journal;
  // Only this run's journal may be cleaned up, and only when no operation is
  // uncertain — a delete-pending resource keeps everything for recovery.
  if (journal.runToken !== config.runToken || !Array.isArray(journal.resources)) {
    throw new Error('Prerequisite journal belongs to another run; cleanup refused.');
  }
  await verifyNoOwnedWorkloads(config.runDir);
  if (journal.resources.some((item) => item.state !== 'created' && item.state !== 'deleted')) {
    throw new Error('A prerequisite operation is uncertain; prerequisites retained.');
  }
  await openAndLogin(page, '/', config.username, config.password, 'admin');
  // Reverse order unwinds the dependency chain: catalog item, then image,
  // then instance type — each re-verified against its journal before the
  // delete, journaled as delete-pending before the request, and recorded
  // as deleted only after the API confirms the resource is gone.
  for (const owned of [...journal.resources].reverse()) {
    if (owned.state === 'deleted') {
      continue;
    }
    if (
      !owned.id ||
      !owned.creationTimestamp ||
      owned.tenant !== 'shared' ||
      owned.project !== ''
    ) {
      throw new Error('Prerequisite ownership is incomplete; cleanup refused.');
    }
    const current = await connectPost<{ object?: Resource }>(page, `${owned.service}/Get`, {
      id: owned.id,
    });
    const resource = current.object;
    if (
      resource?.id !== owned.id ||
      resource.metadata?.name !== owned.name ||
      resource.metadata?.tenant !== owned.tenant ||
      (resource.metadata?.project ?? '') !== owned.project ||
      resource.metadata?.creationTimestamp !== owned.creationTimestamp
    ) {
      throw new Error('Prerequisite identity changed; cleanup refused.');
    }
    // The pending state is journaled before the request is sent: a lost
    // Delete response leaves a record saying exactly that, never an
    // ambiguous gap between "created" and "deleted".
    owned.state = 'delete-pending';
    await save(config.runDir, journal);
    await connectPost(page, `${owned.service}/Delete`, { id: owned.id });
    // A Delete response can arrive while finalizers still keep the resource
    // present. Only a verified not_found from the same service proves the
    // deletion finished, so the deleted state is journaled last.
    await waitForVerifiedAbsence(
      page,
      `${owned.service}/Get`,
      owned.id,
      `Prerequisite "${owned.name}"`,
    );
    owned.state = 'deleted';
    await save(config.runDir, journal);
  }
};
