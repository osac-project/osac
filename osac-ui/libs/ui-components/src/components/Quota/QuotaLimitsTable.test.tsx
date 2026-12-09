import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  QuotaDefaultLimitSchema,
  type QuotaLimit,
  QuotaLimitSchema,
  QuotaScope,
  type QuotaUsageDimension,
  QuotaUsageDimensionSchema,
  ServiceTier,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaLimitsTable from './QuotaLimitsTable';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/v1/quota', () => ({
  useQuotaLimits: vi.fn(),
  useQuotaDefaults: vi.fn(),
  useCreateQuotaLimit: vi.fn(),
  useUpdateQuotaLimit: vi.fn(),
  useDeleteQuotaLimit: vi.fn(),
  useEnabledQuotaServices: vi.fn(),
}));

const HOST_DIMENSION = 'bare_metal.instances.worker-x';

const dimension = (id: string, limit: number, usage: number): QuotaUsageDimension =>
  create(QuotaUsageDimensionSchema, { dimension: id, limit: BigInt(limit), usage: BigInt(usage) });

const limit = (
  project: string,
  dimensionId: string,
  value: number,
  scope: QuotaScope,
): QuotaLimit =>
  create(QuotaLimitSchema, {
    id: `limit-${project}-${dimensionId}`,
    metadata: { name: dimensionId, tenant: 'tenant1', project },
    spec: { dimension: dimensionId, value: BigInt(value), scope },
  });

const tenantUsage = [dimension('compute.vcpus', 24, 8), dimension(HOST_DIMENSION, 4, 1)];
const tenantLimits = [
  limit('', 'compute.vcpus', 24, QuotaScope.TENANT),
  limit('', HOST_DIMENSION, 4, QuotaScope.TENANT),
];
const defaults = [
  create(QuotaDefaultLimitSchema, {
    id: 'default-vcpus',
    metadata: { name: 'compute-vcpus' },
    spec: { dimension: 'compute.vcpus', value: 10n },
  }),
  create(QuotaDefaultLimitSchema, {
    id: 'default-hosts',
    metadata: { name: 'bare-metal' },
    spec: { dimension: HOST_DIMENSION, value: 2n },
  }),
];

// The project only reports usage for some ceiling dimensions. The table must
// still show every ceiling dimension, which is the bug this table fixes.
const projectUsage = [dimension('compute.vcpus', 20, 0), dimension(HOST_DIMENSION, 10, 0)];
const ceilings = new Map<string, bigint>([
  ['compute.vcpus', 20n],
  ['compute.memory_gib', 100n],
  ['storage.volumes', 10n],
  [HOST_DIMENSION, 10n],
]);

const setupMocks = (items: QuotaLimit[]) => {
  vi.mocked(quotaApi.useQuotaLimits).mockReturnValue({
    data: { items },
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
  vi.mocked(quotaApi.useQuotaDefaults).mockReturnValue({
    data: { items: defaults },
    isLoading: false,
    error: undefined,
  } as never);
  vi.mocked(quotaApi.useCreateQuotaLimit).mockReturnValue({
    mutateAsync: vi.fn(),
    isPending: false,
  } as never);
  vi.mocked(quotaApi.useUpdateQuotaLimit).mockReturnValue({
    mutateAsync: vi.fn(),
    isPending: false,
  } as never);
  vi.mocked(quotaApi.useDeleteQuotaLimit).mockReturnValue({
    mutateAsync: vi.fn(),
    isPending: false,
  } as never);
};

const renderTenant = (enabledServices: ServiceTier[]) => {
  vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue(enabledServices);
  return render(
    <TestProviders>
      <QuotaLimitsTable
        tenant="tenant1"
        project=""
        scope={QuotaScope.TENANT}
        usageDimensions={tenantUsage}
        canEdit
      />
    </TestProviders>,
  );
};

describe('QuotaLimitsTable', () => {
  beforeEach(() => {
    vi.resetAllMocks();
  });

  it('shows default, override and usage for one tenant', () => {
    setupMocks(tenantLimits);
    renderTenant([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByRole('grid', { name: 'Tenant quota overrides' })).toBeInTheDocument();
    expect(screen.getByText('10 cores')).toBeInTheDocument();
    expect(screen.getByText('24 cores')).toBeInTheDocument();
    expect(screen.getByText('8 / 24 cores')).toBeInTheDocument();
    expect(screen.getByText('Bare metal (Worker X)')).toBeInTheDocument();
    expect(screen.getByText('1 / 4 hosts')).toBeInTheDocument();
  });

  it('hides the tenant rows of a disabled service tier', () => {
    setupMocks(tenantLimits);
    renderTenant([ServiceTier.CAAS, ServiceTier.VMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.queryByText('Bare metal (Worker X)')).not.toBeInTheDocument();
  });

  it('lists every tenant ceiling dimension for one project', () => {
    setupMocks([]);
    vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue([
      ServiceTier.CAAS,
      ServiceTier.VMAAS,
      ServiceTier.BMAAS,
    ]);
    render(
      <TestProviders>
        <QuotaLimitsTable
          tenant="tenant1"
          project="storefront"
          scope={QuotaScope.PROJECT}
          usageDimensions={projectUsage}
          canEdit
          baselineLimits={ceilings}
          maxLimits={ceilings}
        />
      </TestProviders>,
    );

    expect(screen.getByRole('grid', { name: 'Project quota limits' })).toBeInTheDocument();
    expect(screen.getByText('20 cores')).toBeInTheDocument();
    expect(screen.getByText('100 GiB')).toBeInTheDocument();
    expect(screen.getByText('10 volumes')).toBeInTheDocument();
    expect(screen.getAllByText('Inherit')).toHaveLength(4);
    expect(screen.getByText('0 / 20 cores')).toBeInTheDocument();
    // A catalog dimension the tenant has no ceiling for is not a project row.
    expect(screen.queryByText('Public IPs')).not.toBeInTheDocument();
  });
});
