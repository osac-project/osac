import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import {
  QuotaUsageDimensionSchema,
  QuotaUsageProjectSchema,
  QuotaUsageReportSchema,
  ServiceTier,
} from '@osac/types';
import { tIdentity } from '@osac/ui-components/test-utils/i18n';

import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  formatQuotaValue,
  formatSignedQuotaValue,
  isQuotaDimensionEnabled,
  isQuotaValue,
  projectQuotaCeilings,
  quotaDimensionServiceTier,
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

  it('uses singular units for values of one', () => {
    expect(formatQuotaValue(1n, 'cores')).toBe('1 core');
    expect(formatQuotaValue(2n, 'cores')).toBe('2 cores');
    expect(formatSignedQuotaValue(1n, 'cores')).toBe('+1 core');
    expect(formatSignedQuotaValue(-1n, 'cores')).toBe('-1 core');
    expect(formatSignedQuotaValue(0n, 'cores')).toBe('0 cores');
    expect(formatQuotaValue(1n, 'GiB')).toBe('1 GiB');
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
    expect(quotaTone(1n, 0n)).toBe('danger');
  });

  it('labels the status with the same bands as the tone', () => {
    expect(quotaStatusLabel(tIdentity, 1n, 2n)).toBe('OK');
    expect(quotaStatusLabel(tIdentity, 80n, 100n)).toBe('Near limit');
    expect(quotaStatusLabel(tIdentity, 95n, 100n)).toBe('Critical');
    expect(quotaStatusLabel(tIdentity, 2n, 2n)).toBe('At limit');
    expect(quotaStatusLabel(tIdentity, 3n, 2n)).toBe('Over limit');
    expect(quotaStatusLabel(tIdentity, 0n, 0n)).toBe('Blocked');
  });

  it('keeps the meter and the chip in the same band after rounding', () => {
    expect(quotaTone(749n, 1000n)).toBe('warning');
    expect(quotaStatusLabel(tIdentity, 749n, 1000n)).toBe('Near limit');
    expect(quotaTone(899n, 1000n)).toBe('danger');
    expect(quotaStatusLabel(tIdentity, 899n, 1000n)).toBe('Critical');
  });
});

describe('service-tier filtering', () => {
  it('maps tier-specific dimensions to their service tier', () => {
    expect(quotaDimensionServiceTier('bare_metal.instances.worker-x')).toBe(ServiceTier.BMAAS);
    expect(quotaDimensionServiceTier('caas.control_planes')).toBe(ServiceTier.CAAS);
    expect(quotaDimensionServiceTier('compute.vcpus')).toBe(ServiceTier.VMAAS);
    expect(quotaDimensionServiceTier('storage.fast.gib')).toBeUndefined();
    expect(quotaDimensionServiceTier('network.external_ips')).toBeUndefined();
    expect(quotaDimensionServiceTier('images.count')).toBeUndefined();
  });

  it('hides a dimension whose service tier is not enabled', () => {
    const enabled = [ServiceTier.CAAS, ServiceTier.VMAAS];
    expect(isQuotaDimensionEnabled('compute.vcpus', enabled)).toBe(true);
    expect(isQuotaDimensionEnabled('caas.control_planes', enabled)).toBe(true);
    expect(isQuotaDimensionEnabled('bare_metal.instances.worker-x', enabled)).toBe(false);
    expect(isQuotaDimensionEnabled('storage.fast.gib', enabled)).toBe(true);
  });

  it('filters a list without changing cross-cutting dimensions', () => {
    const dimensions = [
      { id: 'compute.vcpus' },
      { id: 'bare_metal.instances.worker-x' },
      { id: 'storage.fast.gib' },
    ];
    expect(
      filterQuotaDimensions(dimensions, [ServiceTier.VMAAS]).map((dimension) => dimension.id),
    ).toEqual(['compute.vcpus', 'storage.fast.gib']);
  });
});

describe('projectQuotaCeilings', () => {
  const usage = create(QuotaUsageReportSchema, {
    tenant: 'tenant1',
    dimensions: [
      create(QuotaUsageDimensionSchema, {
        dimension: 'compute.vcpus',
        limit: 20n,
        usage: 0n,
      }),
      create(QuotaUsageDimensionSchema, {
        dimension: 'compute.memory_gib',
        limit: 100n,
        usage: 0n,
      }),
    ],
    projects: [
      create(QuotaUsageProjectSchema, {
        project: 'storefront',
        dimensions: [
          create(QuotaUsageDimensionSchema, {
            dimension: 'compute.vcpus',
            limit: 10n,
            usage: 0n,
          }),
        ],
      }),
      create(QuotaUsageProjectSchema, {
        project: 'storefront.orders',
        dimensions: [
          create(QuotaUsageDimensionSchema, {
            dimension: 'compute.vcpus',
            limit: 5n,
            usage: 0n,
          }),
        ],
      }),
    ],
  });

  it('starts from the tenant ceiling for a top-level project', () => {
    const ceilings = projectQuotaCeilings(usage, 'storefront');
    expect(ceilings.get('compute.vcpus')).toBe(20n);
    expect(ceilings.get('compute.memory_gib')).toBe(100n);
  });

  it('tightens the ceiling with the limits of every ancestor', () => {
    const ceilings = projectQuotaCeilings(usage, 'storefront.orders');
    expect(ceilings.get('compute.vcpus')).toBe(10n);
    expect(ceilings.get('compute.memory_gib')).toBe(100n);
  });

  it('ignores the project own limit so it can be raised back to the ceiling', () => {
    const ceilings = projectQuotaCeilings(usage, 'storefront');
    expect(ceilings.get('compute.vcpus')).not.toBe(10n);
  });

  it('returns an empty map when the tenant has no usage report', () => {
    expect(projectQuotaCeilings(undefined, 'storefront').size).toBe(0);
  });
});

describe('isQuotaValue', () => {
  it('accepts the int64 maximum and rejects values outside it', () => {
    expect(isQuotaValue('9223372036854775807')).toBe(true);
    expect(isQuotaValue('9223372036854775808')).toBe(false);
    expect(isQuotaValue('0')).toBe(true);
    expect(isQuotaValue('')).toBe(false);
    expect(isQuotaValue('12a')).toBe(false);
  });
});

describe('quotaResourceName', () => {
  it('fits the API name limit even for a long dimension', () => {
    const name = quotaResourceName('bare_metal.instances.dell-poweredge-r7625');
    expect(name.length).toBeLessThanOrEqual(63);
  });

  it('keeps dimensions that sanitize alike distinct', () => {
    expect(quotaResourceName('compute.gpu.vendor/a')).not.toBe(
      quotaResourceName('compute.gpu.vendor.a'),
    );
  });
});
