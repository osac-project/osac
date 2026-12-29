import { type Page, expect } from '@playwright/test';
import { randomUUID } from 'node:crypto';
import { mkdir, readFile, readdir, rename, writeFile } from 'node:fs/promises';
import path from 'node:path';

import { requireStoragePrerequisiteSettings } from './storage_env';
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

const settings = requireStoragePrerequisiteSettings;

const journalPath = (directory: string) => path.join(directory, 'prerequisites.json');

export class StoragePrerequisitesBlocked extends Error {}

export const storageBlockedReason =
  'Provider administrator cannot list private storage tiers or backends (HTTP 403).';

const save = async (directory: string, journal: Journal, initial = false): Promise<void> => {
  const target = journalPath(directory);
  const data = JSON.stringify(journal);
  if (initial) {
    await writeFile(target, data, { flag: 'wx', mode: 0o600 });
    return;
  }
  const pending = `${target}.${randomUUID()}.pending`;
  await writeFile(pending, data, { flag: 'wx', mode: 0o600 });
  await rename(pending, target);
};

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

export const createStoragePrerequisites = async (page: Page): Promise<void> => {
  const config = settings();
  await mkdir(config.runDir, { mode: 0o700 });
  const journal: Journal = { runToken: config.runToken, resources: [] };
  await save(config.runDir, journal, true);
  process.stderr.write(`Storage prerequisite recovery record: ${journalPath(config.runDir)}\n`);
  await openAndLogin(page, '/', config.username, config.password, 'admin');
  const templates = await connectPost<{ items?: Resource[] }>(
    page,
    `${publicApi}.ComputeInstanceTemplates/List`,
    { limit: 100 },
  );
  const template = (templates.items ?? []).filter((item) => item.metadata?.name === 'ocp-virt-vm');
  if (template.length !== 1 || !template[0].id) {
    throw new Error('The VM provisioning template is unavailable or ambiguous.');
  }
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
  const instanceType = await createResource(
    page,
    config.runDir,
    journal,
    `${privateApi}.InstanceTypes`,
    config.instanceType,
    {
      metadata: { name: config.instanceType, tenant: 'shared' },
      // Small sizing, matching the CI-fit types from OSAC-8800: the storage
      // assertions are disk-focused, and the isolation test runs two VMs
      // concurrently, which must fit a 24 GiB CI node alongside the stack.
      spec: { description: 'Storage UI E2E fixture', vcpus: 2, memoryGib: 4 },
    },
  );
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
  await connectPost(page, `${catalog.service}/Update`, {
    object: { id: catalog.id, published: true },
    updateMask: 'published',
  });
};

const verifyNoOwnedWorkloads = async (directory: string): Promise<void> => {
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
      throw new Error('VM cleanup is incomplete; prerequisites retained.');
    }
  }
};

/** Check the run journal before skipping dependent tests or teardown. */
export const storagePrerequisitesBlocked = async (): Promise<boolean> => {
  const config = settings();
  const journal = JSON.parse(await readFile(journalPath(config.runDir), 'utf8')) as Journal;
  if (journal.runToken !== config.runToken || !Array.isArray(journal.resources)) {
    throw new Error('Prerequisite journal belongs to another run; cleanup refused.');
  }
  if (journal.blocked !== 'private-api-forbidden') {
    return false;
  }
  if (journal.resources.length !== 0) {
    throw new Error('Blocked prerequisite journal contains resources; cleanup requires review.');
  }
  await verifyNoOwnedWorkloads(config.runDir);
  return true;
};

export const deleteStoragePrerequisites = async (page: Page): Promise<void> => {
  const config = settings();
  const journal = JSON.parse(await readFile(journalPath(config.runDir), 'utf8')) as Journal;
  if (journal.runToken !== config.runToken || !Array.isArray(journal.resources)) {
    throw new Error('Prerequisite journal belongs to another run; cleanup refused.');
  }
  await verifyNoOwnedWorkloads(config.runDir);
  if (journal.resources.some((item) => item.state !== 'created' && item.state !== 'deleted')) {
    throw new Error('A prerequisite operation is uncertain; prerequisites retained.');
  }
  await openAndLogin(page, '/', config.username, config.password, 'admin');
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
    if (
      current.object?.id !== owned.id ||
      current.object.metadata?.name !== owned.name ||
      current.object.metadata?.creationTimestamp !== owned.creationTimestamp ||
      (current.object.metadata?.tenant ?? '') !== owned.tenant ||
      (current.object.metadata?.project ?? '') !== owned.project
    ) {
      throw new Error('Prerequisite identity changed; cleanup refused.');
    }
    owned.state = 'delete-pending';
    await save(config.runDir, journal);
    await connectPost(page, `${owned.service}/Delete`, { id: owned.id });
    const id = owned.id;
    await expect
      .poll(
        () =>
          page.evaluate(
            async ({ service, resourceId }) => {
              const response = await fetch(`${service}/Get`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json', 'Connect-Protocol-Version': '1' },
                body: JSON.stringify({ id: resourceId }),
                signal: AbortSignal.timeout(30_000),
              });
              if (response.status === 200) {
                return 'present';
              }
              const body: unknown = await response.json().catch(() => null);
              if (
                response.status === 404 &&
                typeof body === 'object' &&
                body !== null &&
                'code' in body &&
                body.code === 'not_found' &&
                !('object' in body)
              ) {
                return 'absent';
              }
              throw new Error(`Prerequisite verification returned HTTP ${response.status}.`);
            },
            { service: owned.service, resourceId: id },
          ),
        { timeout: 180_000, intervals: [1_000, 2_000, 5_000] },
      )
      .toBe('absent');
    owned.state = 'deleted';
    await save(config.runDir, journal);
  }
};
