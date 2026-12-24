import { type Page, expect, test } from '@playwright/test';
import { randomBytes } from 'node:crypto';

import { type SshKeyIdentity } from '../../../libs/test-utils/src/secrets.page';
import {
  readSshKeyRunState,
  readVmRunState,
  removeSshKeyRunState,
  removeVmRunState,
  writeSshKeyRunState,
  writeVmRunState,
} from '../src/shared/run_state';
import { deleteRunVm, expectVmSshKey, submitRunVm } from '../src/vmaas/vm_run';

const vm = {
  id: 'vm-owned',
  name: 'test-vm',
  tenant: 'tenant-owned',
  project: 'project-owned',
  creationTimestamp: '2026-01-01T00:00:00Z',
};
const key: SshKeyIdentity = {
  id: 'secret-owned',
  name: 'test-key',
  tenant: vm.tenant,
  project: vm.project,
  projectName: 'Project owned',
  creationTimestamp: vm.creationTimestamp,
};
const object = {
  id: vm.id,
  metadata: {
    name: vm.name,
    tenant: vm.tenant,
    project: vm.project,
    creationTimestamp: vm.creationTimestamp,
  },
};
const apiResponse = (status: number, body: unknown) => ({
  ok: () => status >= 200 && status < 300,
  status: () => status,
  json: () => Promise.resolve(body),
  dispose: async () => {},
});

test('persists key and VM identities across split create/delete runs', async () => {
  const runId = randomBytes(8).toString('hex');
  try {
    await writeSshKeyRunState(runId, key);
    await writeVmRunState(runId, vm);
    expect(await readSshKeyRunState(runId)).toEqual(key);
    expect(await readVmRunState(runId, vm.name)).toEqual(vm);
    await writeSshKeyRunState(runId, { ...key, projectName: '' });
    await expect(readSshKeyRunState(runId)).rejects.toThrow('Invalid SSH-key run state');
    await writeVmRunState(runId, { ...vm, id: '' });
    await expect(readVmRunState(runId, vm.name)).rejects.toThrow('Invalid VM run state');
  } finally {
    await removeSshKeyRunState(runId);
    await removeVmRunState(runId, vm.name);
  }
  expect(await readSshKeyRunState(runId)).toBeUndefined();
  expect(await readVmRunState(runId, vm.name)).toBeUndefined();
});

test('records VM ownership before a post-create browser failure', async ({ page }) => {
  const runId = randomBytes(8).toString('hex');
  await page.route('**/vms', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<button onclick="fetch('/api/fulfillment/osac.public.v1.ComputeInstances/Create', {method: 'POST'})">Create</button>`,
    }),
  );
  await page.route('**/osac.public.v1.ComputeInstances/Create', (route) =>
    route.fulfill({ json: { object } }),
  );
  try {
    await page.goto('/vms');
    let recordedVmId: string | undefined;
    await expect(
      submitRunVm(page, runId, vm.name, key, (id) => {
        recordedVmId = id;
        return Promise.resolve();
      }),
    ).rejects.toThrow('toHaveURL');
    expect(await readVmRunState(runId, vm.name)).toEqual(vm);
    expect(recordedVmId).toBe(vm.id);
  } finally {
    await removeVmRunState(runId, vm.name);
  }
});

test('VM cleanup refuses missing ownership, identity changes, and lookup errors before navigation', async () => {
  const runId = randomBytes(8).toString('hex');
  let navigations = 0;
  let status = 200;
  let body: unknown = { object };
  const page = {
    url: () => 'http://example.test/vms',
    goto: () => {
      navigations++;
      return Promise.resolve();
    },
    request: { post: () => Promise.resolve(apiResponse(status, body)) },
  } as unknown as Page;
  try {
    await expect(deleteRunVm(page, runId, vm.name, vm.tenant)).rejects.toThrow(
      'No matching run-owned VM',
    );
    await writeVmRunState(runId, vm);
    for (const metadata of [
      { ...object.metadata, tenant: 'other-tenant' },
      { ...object.metadata, creationTimestamp: '2026-02-01T00:00:00Z' },
    ]) {
      body = { object: { ...object, metadata } };
      await expect(deleteRunVm(page, runId, vm.name, vm.tenant)).rejects.toThrow(
        'VM identity mismatch',
      );
    }
    status = 503;
    await expect(deleteRunVm(page, runId, vm.name, vm.tenant)).rejects.toThrow('HTTP 503');
    status = 404;
    body = {};
    await expect(deleteRunVm(page, runId, vm.name, vm.tenant)).rejects.toThrow('HTTP 404');
    body = { code: 'not_found' };
    expect(await deleteRunVm(page, runId, vm.name, vm.tenant)).toBe(false);
    expect(navigations).toBe(0);
  } finally {
    await removeVmRunState(runId, vm.name);
  }
});

test('rejects a persisted VM association to a different SSH key', async () => {
  const page = {
    url: () => 'http://example.test/vms/vm-owned',
    request: {
      post: () =>
        Promise.resolve(
          apiResponse(200, { object: { ...object, spec: { sshKey: { id: 'other-key' } } } }),
        ),
    },
  } as unknown as Page;
  await expect(expectVmSshKey(page, vm, key)).rejects.toThrow('Persisted VM SSH-key reference');
});
