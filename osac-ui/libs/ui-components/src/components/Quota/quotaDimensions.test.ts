import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { BareMetalInstanceTypeSchema, InstanceTypeSchema, StorageTierSchema } from '@osac/types';
import { tIdentity } from '@osac/ui-components/test-utils/i18n';

import {
  describeQuotaDimension,
  describeQuotaDimensions,
  dynamicQuotaDimensions,
  isQuotaValue,
  quotaPercent,
  quotaResourceName,
  quotaStatusLabel,
  quotaTone,
} from './quotaDimensions';

describe('quotaDimensions', () => {
  it('describes a known dimension', () => {
    expect(describeQuotaDimension('compute.vcpus')).toMatchObject({
      label: 'vCPUs',
      unit: 'cores',
      domain: 'Compute',
    });
  });

  it('humanizes a GPU resource name', () => {
    expect(describeQuotaDimension('compute.gpu.nvidia.com/gpu')).toMatchObject({
      label: 'GPU (Nvidia.com Gpu)',
      unit: 'GPUs',
      domain: 'Compute',
    });
  });

  it('humanizes a storage tier', () => {
    expect(describeQuotaDimension('storage.fast.gib')).toMatchObject({
      label: 'Fast capacity',
      unit: 'GiB',
      domain: 'Storage',
    });
  });

  it('humanizes a bare metal instance dimension', () => {
    expect(describeQuotaDimension('bare_metal.instances.worker-x')).toMatchObject({
      label: 'Bare metal (Worker X)',
      unit: 'hosts',
      domain: 'Bare metal',
    });
  });

  it('deduplicates and orders dimensions by domain', () => {
    const dimensions = describeQuotaDimensions([
      'network.external_ips',
      'compute.vcpus',
      'caas.control_planes',
      'compute.vcpus',
      'bare_metal.instances.worker-x',
    ]);
    expect(dimensions.map((dimension) => dimension.id)).toEqual([
      'bare_metal.instances.worker-x',
      'caas.control_planes',
      'compute.vcpus',
      'network.external_ips',
    ]);
  });

  it('computes the percentage only when a limit exists', () => {
    expect(quotaPercent(50n, 100n)).toBe(50);
    expect(quotaPercent(150n, 100n)).toBe(100);
    expect(quotaPercent(5n, 0n)).toBeUndefined();
  });

  it('maps usage to a tone', () => {
    expect(quotaTone(10n, 100n)).toBe('success');
    expect(quotaTone(80n, 100n)).toBe('warning');
    expect(quotaTone(95n, 100n)).toBe('danger');
    expect(quotaTone(100n, 100n)).toBe('danger');
    expect(quotaTone(0n, 0n)).toBe('info');
  });

  it('labels the status', () => {
    expect(quotaStatusLabel(tIdentity, 1n, 2n)).toBe('OK');
    expect(quotaStatusLabel(tIdentity, 2n, 2n)).toBe('At limit');
    expect(quotaStatusLabel(tIdentity, 3n, 2n)).toBe('Over limit');
    expect(quotaStatusLabel(tIdentity, 0n, 0n)).toBe('Blocked');
  });
});

describe('dynamicQuotaDimensions', () => {
  it('derives storage, bare metal and GPU dimensions from the type lists', () => {
    const dimensions = dynamicQuotaDimensions({
      storageTiers: [
        create(StorageTierSchema, { id: 'local', metadata: { name: 'local' } }),
        create(StorageTierSchema, { id: 'fast', metadata: { name: 'fast' } }),
      ],
      bareMetalInstanceTypes: [
        create(BareMetalInstanceTypeSchema, { id: 'worker-x', metadata: { name: 'worker-x' } }),
      ],
      instanceTypes: [
        create(InstanceTypeSchema, {
          id: 'gpu-large',
          metadata: { name: 'gpu-large' },
          spec: {
            vcpus: 8,
            memoryGib: 32,
            description: 'gpu',
            state: 1,
            gpu: { pciDeviceSelector: '10DE:20B0', resourceName: 'nvidia.com/A100', count: 1 },
          },
        }),
        create(InstanceTypeSchema, {
          id: 'plain',
          metadata: { name: 'plain' },
          spec: { vcpus: 2, memoryGib: 4, description: 'plain', state: 1 },
        }),
      ],
    });
    expect(dimensions.map((dimension) => dimension.id)).toEqual([
      'bare_metal.instances.worker-x',
      'compute.gpu.nvidia.com/A100',
      'storage.local.gib',
      'storage.fast.gib',
    ]);
    expect(dimensions.find((dimension) => dimension.id === 'storage.fast.gib')?.label).toBe(
      'Fast capacity',
    );
    expect(
      dimensions.find((dimension) => dimension.id === 'bare_metal.instances.worker-x')?.label,
    ).toBe('Bare metal (Worker X)');
  });
});

describe('quotaResourceName', () => {
  it('fits the API name limit even for a long dimension', () => {
    const name = quotaResourceName('bare_metal.instances.dell-poweredge-r7625');
    expect(name.length).toBeLessThanOrEqual(63);
    expect(name).toMatch(/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/);
  });

  it('keeps dimensions that sanitize alike distinct', () => {
    expect(quotaResourceName('compute.gpu.vendor/a')).not.toBe(
      quotaResourceName('compute.gpu.vendor.a'),
    );
  });

  it('rejects values above int64', () => {
    expect(isQuotaValue('9223372036854775807')).toBe(true);
    expect(isQuotaValue('9223372036854775808')).toBe(false);
    expect(isQuotaValue('12x')).toBe(false);
  });
});
