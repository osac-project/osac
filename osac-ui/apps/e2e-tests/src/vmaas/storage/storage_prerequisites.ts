import { type Page, expect } from '@playwright/test';
import { randomUUID } from 'node:crypto';
import { mkdir, readFile, readdir, rename, writeFile } from 'node:fs/promises';
import path from 'node:path';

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
}

const publicApi = '/api/fulfillment/osac.public.v1';
const privateApi = '/api/fulfillment/osac.private.v1';

const settings = () => {
  const runDir = process.env.OSAC_STORAGE_E2E_RUN_DIR ?? '';
  const runToken = process.env.OSAC_STORAGE_E2E_RUN_TOKEN ?? '';
  const catalog = process.env.OSAC_STORAGE_E2E_CATALOG ?? '';
  const image = process.env.OSAC_STORAGE_E2E_DISK_IMAGE ?? '';
  const instanceType = process.env.OSAC_STORAGE_E2E_INSTANCE_TYPE ?? '';
  const tier = process.env.OSAC_STORAGE_E2E_TIER ?? '';
  const username = process.env.OSAC_ADMIN_USERNAME ?? '';
  const password = process.env.OSAC_ADMIN_PASSWORD ?? '';
  if (
    !runDir ||
    !runToken ||
    !catalog ||
    !image ||
    !instanceType ||
    !tier ||
    !username ||
    !password ||
    process.env.OSAC_STORAGE_E2E_ALLOW_CREATE_DELETE !== 'true'
  ) {
    throw new Error(
      'Automatic Storage prerequisites require administrator credentials, an LVMS tier and create/delete authorization.',
    );
  }
  return { runDir, runToken, catalog, image, instanceType, tier, username, password };
};

const journalPath = (directory: string) => path.join(directory, 'prerequisites.json');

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
  const tiers = await connectPost<{ items?: Resource[] }>(page, `${privateApi}.StorageTiers/List`, {
    limit: 100,
  });
  const backends = await connectPost<{ items?: Resource[] }>(
    page,
    `${privateApi}.StorageBackends/List`,
    { limit: 100 },
  );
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
      spec: { description: 'Storage UI E2E fixture', vcpus: 4, memoryGib: 8 },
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
