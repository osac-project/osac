import { chmodSync, readFileSync, writeFileSync } from 'node:fs';
import { readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import type { ResourceIdentity } from '../../../../libs/test-utils/src/resource_identity';
import type { SshKeyIdentity } from '../../../../libs/test-utils/src/secrets.page';
import type { TenantIdentity } from '../../../../libs/test-utils/src/tenants.page';

export type VmIdentity = ResourceIdentity;

export interface TenantRunState extends TenantIdentity {
  sshKeyCreationStarted?: boolean;
}

export interface VmaasFullFlowRunState {
  catalogTestRunId: string;
  diskImageTestRunId: string;
  storageTierTestRunId: string;
}

const testInstance = process.env.OSAC_E2E_INSTANCE ?? '1';
if (!/^[0-9]+$/.test(testInstance)) {
  throw new Error('OSAC_E2E_INSTANCE must be a non-negative integer.');
}

const runStateFile = path.join(tmpdir(), `osac-vmaas-full-flow-state-${testInstance}.json`);
const runIdPattern = /^[a-z0-9]{1,32}$/i;

const tenantRunStateFile = (runId: string): string => {
  if (!runIdPattern.test(runId)) {
    throw new Error('Invalid VMaaS tenant run ID.');
  }
  return path.join(tmpdir(), `osac-vmaas-tenant-${testInstance}-${runId}.json`);
};

/** Record the identity returned by the successful browser Create request. */
export const writeTenantRunState = async (runId: string, tenant: TenantIdentity): Promise<void> => {
  const state: TenantRunState = { ...tenant, sshKeyCreationStarted: false };
  await writeFile(tenantRunStateFile(runId), `${JSON.stringify(state)}\n`, { mode: 0o600 });
};

export const readTenantRunState = async (runId: string): Promise<TenantRunState | undefined> => {
  try {
    const tenant = JSON.parse(await readFile(tenantRunStateFile(runId), 'utf8')) as TenantRunState;
    if (
      typeof tenant?.id !== 'string' ||
      typeof tenant.creationTimestamp !== 'string' ||
      !Number.isFinite(Date.parse(tenant.creationTimestamp)) ||
      (tenant.sshKeyCreationStarted !== undefined &&
        typeof tenant.sshKeyCreationStarted !== 'boolean')
    ) {
      throw new Error('Invalid VMaaS tenant run state.');
    }
    return tenant;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') {
      return undefined;
    }
    throw error;
  }
};

/** Mark the attempt before any key can be submitted, so missing identity remains unsafe. */
export const markSshKeyCreationStarted = async (runId: string): Promise<void> => {
  const tenant = await readTenantRunState(runId);
  if (!tenant) {
    throw new Error('SSH-key creation requires the run-owned tenant identity.');
  }
  await writeFile(
    tenantRunStateFile(runId),
    `${JSON.stringify({ ...tenant, sshKeyCreationStarted: true })}\n`,
    { mode: 0o600 },
  );
};

export const removeTenantRunState = (runId: string): Promise<void> =>
  rm(tenantRunStateFile(runId), { force: true });

const sshKeyRunStateFile = (runId: string): string => `${tenantRunStateFile(runId)}.ssh-key`;

export const writeSshKeyRunState = async (runId: string, key: SshKeyIdentity): Promise<void> => {
  await writeFile(sshKeyRunStateFile(runId), `${JSON.stringify(key)}\n`, { mode: 0o600 });
};

export const readSshKeyRunState = async (runId: string): Promise<SshKeyIdentity | undefined> => {
  try {
    const key = JSON.parse(await readFile(sshKeyRunStateFile(runId), 'utf8')) as SshKeyIdentity;
    if (
      !key ||
      ![key.id, key.name, key.tenant, key.projectName].every(
        (value) => typeof value === 'string' && value.length > 0,
      ) ||
      typeof key.project !== 'string' ||
      typeof key.creationTimestamp !== 'string' ||
      !Number.isFinite(Date.parse(key.creationTimestamp))
    ) {
      throw new Error('Invalid SSH-key run state; refusing resource selection or deletion.');
    }
    return key;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') {
      return undefined;
    }
    throw error;
  }
};

export const removeSshKeyRunState = (runId: string): Promise<void> =>
  rm(sshKeyRunStateFile(runId), { force: true });

/** Missing or legacy state is not evidence that no key was created. */
export const getTenantSshKeyForCleanup = async (
  runId: string,
  tenant: TenantRunState,
): Promise<SshKeyIdentity | undefined> => {
  const key = await readSshKeyRunState(runId);
  if (key ? key.tenant !== tenant.id : tenant.sshKeyCreationStarted !== false) {
    throw new Error('SSH-key ownership is unavailable; retaining the key and tenant.');
  }
  return key;
};

const vmRunStateFile = (runId: string, name: string): string => {
  if (!/^[a-zA-Z0-9._-]+$/.test(name)) {
    throw new Error('Invalid VM run-state name.');
  }
  return `${tenantRunStateFile(runId)}.vm-${name}`;
};

export const writeVmRunState = async (runId: string, vm: VmIdentity): Promise<void> => {
  await writeFile(vmRunStateFile(runId, vm.name), `${JSON.stringify(vm)}\n`, { mode: 0o600 });
};

export const readVmRunState = async (
  runId: string,
  name: string,
): Promise<VmIdentity | undefined> => {
  try {
    const vm = JSON.parse(await readFile(vmRunStateFile(runId, name), 'utf8')) as VmIdentity;
    if (
      !vm ||
      ![vm.id, vm.name, vm.tenant].every(
        (value) => typeof value === 'string' && value.length > 0,
      ) ||
      vm.name !== name ||
      typeof vm.project !== 'string' ||
      typeof vm.creationTimestamp !== 'string' ||
      !Number.isFinite(Date.parse(vm.creationTimestamp))
    ) {
      throw new Error('Invalid VM run state; refusing deletion.');
    }
    return vm;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') {
      return undefined;
    }
    throw error;
  }
};

export const removeVmRunState = (runId: string, name: string): Promise<void> =>
  rm(vmRunStateFile(runId, name), { force: true });

const validateRunState = (value: unknown): VmaasFullFlowRunState => {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    throw new Error(`Invalid VMaaS full-flow state in ${runStateFile}.`);
  }

  const state = value as Record<string, unknown>;
  for (const field of ['catalogTestRunId', 'diskImageTestRunId', 'storageTierTestRunId']) {
    const fieldValue = state[field];
    if (typeof fieldValue !== 'string' || !runIdPattern.test(fieldValue)) {
      throw new Error(`Invalid ${field} in VMaaS full-flow state ${runStateFile}.`);
    }
  }

  return {
    catalogTestRunId: state.catalogTestRunId as string,
    diskImageTestRunId: state.diskImageTestRunId as string,
    storageTierTestRunId: state.storageTierTestRunId as string,
  };
};

/** Read the most recent VMaaS run IDs, or fail with an actionable message. */
export const readVmaasFullFlowRunState = (): VmaasFullFlowRunState => {
  try {
    return validateRunState(JSON.parse(readFileSync(runStateFile, 'utf8')));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') {
      throw new Error(
        `VMaaS deletion requires ${runStateFile}. Run the creation flow first, ` +
          'or provide the original OSAC_*_TEST_RUN_ID values.',
      );
    }
    throw error;
  }
};

/** Persist non-secret run IDs for a later deletion-only invocation. */
export const writeVmaasFullFlowRunState = (state: VmaasFullFlowRunState): void => {
  writeFileSync(runStateFile, `${JSON.stringify(validateRunState(state))}\n`, {
    encoding: 'utf8',
    mode: 0o600,
  });
  chmodSync(runStateFile, 0o600);
};

/** Remove the state only after the complete resource cleanup succeeds. */
export const removeVmaasFullFlowRunState = async (): Promise<void> => {
  await rm(runStateFile, { force: true });
};
