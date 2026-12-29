import { expect } from '@playwright/test';
import { isIPv4 } from 'node:net';

import { expectOsacCommandSucceeded, runOsacCommand } from './cli';

const cliRunningState = 'RUNNING';

export interface InstanceTypeGpuConfiguration {
  count: number;
  resourceName: string;
  pciDeviceSelector: string;
}

export interface InstanceTypeConfiguration {
  name: string;
  vcpus: number;
  memoryGib: number;
  gpu?: InstanceTypeGpuConfiguration;
}

export interface ComputeInstanceConfiguration {
  desired: InstanceTypeConfiguration;
  active: InstanceTypeConfiguration;
}

export type InstanceTypeConfigurationExpectation = Partial<InstanceTypeConfiguration> & {
  gpu?: Partial<InstanceTypeGpuConfiguration>;
};

export interface ComputeInstanceConfigurationExpectation {
  desired?: InstanceTypeConfigurationExpectation;
  active?: InstanceTypeConfigurationExpectation;
}

interface InstanceTypeReference {
  id?: string;
  name?: string;
}

interface ComputeInstance {
  id?: string;
  metadata?: { name?: string };
  spec?: {
    catalog_item?: { id?: string };
    instance_type?: InstanceTypeReference;
    disk_image?: { name?: string };
    network_attachments?: { subnet?: { id?: string } }[];
  };
  status?: {
    state?: string;
    external_ip_address?: string;
    compute_network_attachment_statuses?: { subnet_ref?: string; ip_address?: string }[];
    interfaces?: { name?: string; ip_address?: string }[];
    last_restarted_at?: string;
    instance_type?: InstanceTypeReference;
  };
}

interface InstanceTypeResource {
  metadata?: {
    name?: string;
  };
  spec?: {
    vcpus?: number;
    memory_gib?: number;
    gpu?: {
      count?: number;
      resource_name?: string;
      pci_device_selector?: string;
    };
  };
}

const parseResource = <T>(stdout: string, description: string): T => {
  const parsed: unknown = JSON.parse(stdout);
  if (Array.isArray(parsed) && parsed[0]) {
    return parsed[0] as T;
  }
  if (parsed !== null && typeof parsed === 'object') {
    const items = (parsed as { items?: unknown }).items;
    if (Array.isArray(items) && items[0]) {
      return items[0] as T;
    }
    return parsed as T;
  }
  throw new Error(`The CLI returned an unexpected response while getting ${description}.`);
};

/** Wait until the CLI reports the expected power state. */
export const expectComputeInstanceState = async (
  tenantName: string,
  name: string,
  state: 'RUNNING' | 'STOPPED' | 'STARTING',
  timeout = 180_000,
): Promise<void> => {
  await expect
    .poll(
      async () => {
        const result = await readComputeInstance(tenantName, name);
        if (result.exitCode !== 0) {
          return 'CLI read failed';
        }
        return parseResource<ComputeInstance>(result.stdout, `compute instance '${name}'`).status
          ?.state;
      },
      {
        message: `Wait for CLI to report compute instance '${name}' as ${state}`,
        timeout,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toBe(`COMPUTE_INSTANCE_STATE_${state}`);
};

const readComputeInstance = async (tenantName: string, name: string) =>
  runOsacCommand(['--tenant', tenantName, 'get', 'computeinstance', name, '--output', 'json']);

const getComputeInstance = async (tenantName: string, name: string): Promise<ComputeInstance> => {
  const result = await readComputeInstance(tenantName, name);
  expectOsacCommandSucceeded(result, `Get compute instance '${name}'`);
  return parseResource<ComputeInstance>(result.stdout, `compute instance '${name}'`);
};

const internalIpAddress = ({ spec, status }: ComputeInstance): string => {
  const subnetId = spec?.network_attachments?.[0]?.subnet?.id;
  const attachment = status?.compute_network_attachment_statuses?.find(
    (entry) => subnetId && entry.subnet_ref === subnetId,
  );
  // Some providers report the primary address only on the default interface (OSAC-8719).
  return (
    attachment?.ip_address ||
    status?.interfaces?.find((iface) => iface.name === 'default')?.ip_address ||
    ''
  );
};

export interface CreatedVm {
  id: string;
  name: string;
  instanceType: string;
  diskImage: string;
  internalIp: string;
  externalIp?: string;
}

/** Require an internal IPv4 address and validate the external address when assigned. */
export const expectComputeInstanceCreation = async (
  tenantName: string,
  expected: Pick<CreatedVm, 'id' | 'name' | 'instanceType' | 'diskImage'>,
  timeout = 60_000,
): Promise<CreatedVm> => {
  const { name } = expected;
  let vm: CreatedVm | undefined;
  await expect
    .poll(
      async () => {
        const instance = await getComputeInstance(tenantName, name);
        const externalIp = instance.status?.external_ip_address;
        vm = {
          id: instance.id ?? '',
          name: instance.metadata?.name ?? '',
          instanceType: instance.spec?.instance_type?.name ?? '',
          diskImage: instance.spec?.disk_image?.name ?? '',
          internalIp: internalIpAddress(instance),
          externalIp: externalIp === '' ? undefined : externalIp,
        };
        expect(vm).toMatchObject(expected);
        return {
          state: instance.status?.state,
          hasInternalIPv4: isIPv4(vm.internalIp),
          externalIpValidIfAssigned: vm.externalIp === undefined || isIPv4(vm.externalIp),
        };
      },
      {
        message: `Wait for CLI to report '${name}' running with a valid internal IPv4 and any assigned external IPv4`,
        timeout,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toEqual({
      state: 'COMPUTE_INSTANCE_STATE_RUNNING',
      hasInternalIPv4: true,
      externalIpValidIfAssigned: true,
    });
  if (!vm) {
    throw new Error('The CLI did not return a VM.');
  }
  // describe currently omits the configuration and IPs checked above (OSAC-8723).
  const result = await runOsacCommand([
    '--tenant',
    tenantName,
    'describe',
    'computeinstance',
    name,
  ]);
  expectOsacCommandSucceeded(result, `Describe compute instance '${name}'`);
  expect(result.stdout.match(/^ID:\s+(\S+)/m)?.[1]).toBe(vm.id);
  expect(result.stdout.match(/^State:\s+(\S+)/m)?.[1]).toBe(cliRunningState);
  return vm;
};

/** An automatic assignment can finish between the CLI read and opening the UI. */
export const getVmExternalIp = async (
  tenantName: string,
  vm: CreatedVm,
): Promise<string | undefined> => {
  if (vm.externalIp) {
    return vm.externalIp;
  }
  const instance = await getComputeInstance(tenantName, vm.name);
  expect(instance.id).toBe(vm.id);
  const address = instance.status?.external_ip_address;
  if (address === undefined || address === '') {
    return undefined;
  }
  expect(isIPv4(address), 'External IP must be an IPv4 address').toBe(true);
  return address;
};

/** Verify the VM references the catalog item from which it was launched. */
export const expectComputeInstanceCatalogItem = async (
  tenantName: string,
  name: string,
  catalogItemId: string,
): Promise<void> => {
  const computeInstance = await getComputeInstance(tenantName, name);
  expect(computeInstance.spec?.catalog_item?.id).toBe(catalogItemId);
};

/**
 * Return the ID of the tenant compute instance with this name, if it exists.
 *
 * The CLI answers a missing instance with a successful call whose JSON payload is
 * an empty list, so absence is decided by the payload, never by the exit code.
 * Any other failure is raised: a timeout or an authentication error must not be
 * mistaken for a confirmed deletion.
 */
export const findComputeInstanceIdByName = async (
  tenantName: string,
  name: string,
): Promise<string | undefined> => {
  const result = await readComputeInstance(tenantName, name);
  expectOsacCommandSucceeded(result, `Get compute instance '${name}'`);

  const parsed: unknown = JSON.parse(result.stdout);
  if (Array.isArray(parsed)) {
    // The CLI prints an empty list when nothing matches.
    return undefined;
  }
  const id = (parsed as { id?: unknown } | null)?.id;
  if (typeof id !== 'string' || id.length === 0) {
    throw new Error(`The CLI returned an unexpected response while getting '${name}'.`);
  }
  return id;
};

/** Wait until no compute instance with this name remains in the tenant. */
export const expectComputeInstanceAbsentByName = async (
  tenantName: string,
  name: string,
  timeout = 180_000,
): Promise<void> => {
  await expect
    .poll(() => findComputeInstanceIdByName(tenantName, name), {
      message: `Wait for compute instance '${name}' to be deleted`,
      timeout,
      intervals: [1_000, 2_000, 5_000],
    })
    .toBeUndefined();
};

/** Confirm deletion through the API, independently of the VM list in the UI. */
export const expectComputeInstanceDeleted = async (
  tenantName: string,
  name: string,
  timeout = 180_000,
): Promise<void> => {
  await expect
    .poll(
      async () => {
        const result = await runOsacCommand([
          '--tenant',
          tenantName,
          'get',
          'computeinstance',
          '--filter',
          `this.metadata.name == ${JSON.stringify(name)}`,
          '--output',
          'json',
        ]);
        expectOsacCommandSucceeded(result, `List compute instance '${name}'`);
        const instances: unknown = JSON.parse(result.stdout);
        if (Array.isArray(instances)) {
          return instances.length;
        }
        if (instances !== null && typeof instances === 'object' && 'id' in instances) {
          const instance = instances as { metadata?: { name?: string } };
          if (instance.metadata?.name !== name) {
            throw new Error('The CLI returned an unexpected compute instance.');
          }
          return 1;
        }
        throw new Error('The CLI returned an unexpected compute instance list.');
      },
      {
        message: `Wait for compute instance '${name}' to be deleted`,
        timeout,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toBe(0);
};

/** Return the time the controller last processed a restart, if any. */
export const getComputeInstanceLastRestartedAt = async (
  tenantName: string,
  name: string,
): Promise<string | undefined> => {
  const computeInstance = await getComputeInstance(tenantName, name);
  return computeInstance.status?.last_restarted_at;
};

const getInstanceType = async (
  tenantName: string,
  reference: InstanceTypeReference,
  role: 'desired' | 'active',
): Promise<InstanceTypeConfiguration> => {
  const referenceName = reference.name?.trim() || reference.id?.trim();
  if (!referenceName) {
    throw new Error(`The compute instance has no ${role} instance type reference.`);
  }

  const result = await runOsacCommand([
    '--tenant',
    tenantName,
    'get',
    'instancetype',
    referenceName,
    '--output',
    'json',
  ]);
  expectOsacCommandSucceeded(result, `Get ${role} instance type '${referenceName}'`);

  const instanceType = parseResource<InstanceTypeResource>(
    result.stdout,
    `${role} instance type '${referenceName}'`,
  );
  const name = instanceType.metadata?.name ?? reference.name ?? referenceName;
  const vcpus = instanceType.spec?.vcpus;
  const memoryGib = instanceType.spec?.memory_gib;
  if (!name || typeof vcpus !== 'number' || typeof memoryGib !== 'number') {
    throw new Error(`Instance type '${referenceName}' does not contain complete sizing data.`);
  }

  const gpu = instanceType.spec?.gpu;
  if (gpu !== undefined) {
    if (
      typeof gpu.count !== 'number' ||
      typeof gpu.resource_name !== 'string' ||
      typeof gpu.pci_device_selector !== 'string'
    ) {
      throw new Error(`Instance type '${referenceName}' does not contain complete GPU data.`);
    }
  }

  return {
    name,
    vcpus,
    memoryGib,
    ...(gpu
      ? {
          gpu: {
            count: gpu.count as number,
            resourceName: gpu.resource_name as string,
            pciDeviceSelector: gpu.pci_device_selector as string,
          },
        }
      : {}),
  };
};

/**
 * Read the requested and currently active VM sizing from the OSAC API.
 *
 * `spec.instance_type` is the requested type, while `status.instance_type` is
 * the type currently running. The latter intentionally remains on the old
 * type while a running VM waits for a restart after resize.
 */
export const getComputeInstanceConfiguration = async (
  tenantName: string,
  name: string,
): Promise<ComputeInstanceConfiguration> => {
  const computeInstance = await getComputeInstance(tenantName, name);
  const desiredReference = computeInstance.spec?.instance_type;
  const activeReference = computeInstance.status?.instance_type;
  if (!desiredReference || !activeReference) {
    throw new Error(`Compute instance '${name}' does not expose both desired and active types.`);
  }

  const desiredReferenceKey = desiredReference.id ?? desiredReference.name;
  const activeReferenceKey = activeReference.id ?? activeReference.name;
  if (desiredReferenceKey && desiredReferenceKey === activeReferenceKey) {
    const configuration = await getInstanceType(tenantName, desiredReference, 'desired');
    return { desired: configuration, active: configuration };
  }

  const [desired, active] = await Promise.all([
    getInstanceType(tenantName, desiredReference, 'desired'),
    getInstanceType(tenantName, activeReference, 'active'),
  ]);
  return { desired, active };
};

/** Wait until the requested and active VM sizing match the expected values. */
export const expectComputeInstanceConfiguration = async (
  tenantName: string,
  name: string,
  expected: ComputeInstanceConfigurationExpectation,
  timeout = 180_000,
): Promise<void> => {
  await expect
    .poll(() => getComputeInstanceConfiguration(tenantName, name), {
      message: `Wait for compute instance '${name}' configuration to match the expected sizing`,
      timeout,
      intervals: [1_000, 2_000, 5_000],
    })
    .toMatchObject(expected as Record<string, unknown>);
};
