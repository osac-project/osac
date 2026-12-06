import { describe, expect, it } from 'vitest';

import { tIdentity } from '@osac/ui-components/test-utils/i18n';

import {
  describeQuotaDimension,
  describeQuotaDimensions,
  quotaPercent,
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
