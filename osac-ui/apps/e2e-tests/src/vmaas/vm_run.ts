import { type APIResponse, type Page, type Response, expect } from '@playwright/test';

import { VmCreatePage } from '../../../../libs/locators/vms';
import type { SshKeyIdentity } from '../../../../libs/test-utils/src/secrets.page';
import { deleteVmIfPresent, expectVmDetailsPage } from '../../../../libs/test-utils/src/vms.page';
import { type VmIdentity, readVmRunState, writeVmRunState } from '../shared/run_state';

const vmApi = '/api/fulfillment/osac.public.v1.ComputeInstances';

const readVm = async (response: Response | APIResponse): Promise<VmIdentity> => {
  if (!response.ok()) {
    throw new Error(`VM identity lookup failed (HTTP ${response.status()}).`);
  }
  const { object } = (await response.json()) as {
    object?: {
      id?: string;
      metadata?: {
        name?: string;
        tenant?: string;
        project?: string;
        creationTimestamp?: string;
      };
    };
  };
  const metadata = object?.metadata;
  if (
    typeof object?.id !== 'string' ||
    !object.id ||
    typeof metadata?.name !== 'string' ||
    !metadata.name ||
    typeof metadata.tenant !== 'string' ||
    !metadata.tenant ||
    (metadata.project !== undefined && typeof metadata.project !== 'string') ||
    typeof metadata.creationTimestamp !== 'string' ||
    !Number.isFinite(Date.parse(metadata.creationTimestamp))
  ) {
    throw new Error('VM response did not contain a complete ownership identity.');
  }
  return {
    id: object.id,
    name: metadata.name,
    tenant: metadata.tenant,
    project: metadata.project ?? '',
    creationTimestamp: metadata.creationTimestamp,
  };
};

/** Record Create before assertions, so a later failure still allows verified cleanup. */
export const submitRunVm = async (
  page: Page,
  runId: string,
  name: string,
  key: SshKeyIdentity,
): Promise<void> => {
  const [response] = await Promise.all([
    page.waitForResponse(
      (result) =>
        new URL(result.url()).pathname === `${vmApi}/Create` &&
        result.request().method() === 'POST',
    ),
    page.getByRole(...VmCreatePage.create).click(),
  ]);
  const vm = await readVm(response);
  if (vm.name !== name || vm.tenant !== key.tenant || vm.project !== key.project) {
    throw new Error('Created VM does not match the run tenant, project, and name.');
  }
  await writeVmRunState(runId, vm);
  await expectVmDetailsPage(page, name);
  await expectVmSshKey(page, vm, key);
};

/** Read persisted VM configuration; wizard selection alone does not prove association. */
export const expectVmSshKey = async (
  page: Page,
  vm: VmIdentity,
  key: SshKeyIdentity,
): Promise<void> => {
  const response = await page.request.post(new URL(`${vmApi}/Get`, page.url()).href, {
    data: { id: vm.id },
    headers: { 'Connect-Protocol-Version': '1' },
  });
  try {
    const current = await readVm(response);
    expect(current).toEqual(vm);
    const body = (await response.json()) as { object?: { spec?: { sshKey?: { id?: string } } } };
    expect(body.object?.spec?.sshKey?.id, 'Persisted VM SSH-key reference').toBe(key.id);
  } finally {
    await response.dispose();
  }
  await expect(page.getByRole('link', { name: key.name, exact: true })).toHaveAttribute(
    'href',
    `/secrets/${key.id}`,
  );
};

/** Never fall back to deleting a same-named VM without a recorded identity. */
export const deleteRunVm = async (
  page: Page,
  runId: string,
  name: string,
  tenant: string,
): Promise<boolean> => {
  const owned = await readVmRunState(runId, name);
  if (!owned || owned.tenant !== tenant) {
    throw new Error('No matching run-owned VM identity; retaining the VM, SSH key and tenant.');
  }
  const response = await page.request.post(new URL(`${vmApi}/Get`, page.url()).href, {
    data: { id: owned.id },
    headers: { 'Connect-Protocol-Version': '1' },
  });
  try {
    if (
      response.status() === 404 &&
      ((await response.json()) as { code?: string }).code === 'not_found'
    ) {
      return false;
    }
    const current = await readVm(response);
    if (
      (Object.keys(current) as (keyof VmIdentity)[]).some(
        (field) => current[field] !== owned[field],
      )
    ) {
      throw new Error('VM identity mismatch; refusing deletion.');
    }
  } finally {
    await response.dispose();
  }
  await page.goto(`/vms/${encodeURIComponent(owned.id)}`);
  return deleteVmIfPresent(page, name);
};
