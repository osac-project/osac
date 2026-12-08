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

import QuotaTenantOverridesTable from './QuotaTenantOverridesTable';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/v1/quota', () => ({
  useQuotaLimits: vi.fn(),
  useQuotaDefaults: vi.fn(),
  useCreateQuotaLimit: vi.fn(),
  useUpdateQuotaLimit: vi.fn(),
  useDeleteQuotaLimit: vi.fn(),
  useEnabledQuotaServices: vi.fn(),
}));

const dimension = (id: string, limit: number, usage: number): QuotaUsageDimension =>
  create(QuotaUsageDimensionSchema, { dimension: id, limit: BigInt(limit), usage: BigInt(usage) });

const override = (dimensionId: string, value: number): QuotaLimit =>
  create(QuotaLimitSchema, {
    id: `limit-${dimensionId}`,
    metadata: { name: dimensionId, tenant: 'tenant1', project: '' },
    spec: { dimension: dimensionId, value: BigInt(value), scope: QuotaScope.TENANT },
  });

const usageDimensions = [dimension('compute.vcpus', 24, 8)];
const limits = [override('compute.vcpus', 24)];
const defaults = [
  create(QuotaDefaultLimitSchema, {
    id: 'default-vcpus',
    metadata: { name: 'compute-vcpus' },
    spec: { dimension: 'compute.vcpus', value: 10n },
  }),
];

const renderTable = (enabledServices: ServiceTier[]) => {
  vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue(enabledServices);
  return render(
    <TestProviders>
      <QuotaTenantOverridesTable tenant="tenant1" usageDimensions={usageDimensions} canEdit />
    </TestProviders>,
  );
};

describe('QuotaTenantOverridesTable', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(quotaApi.useQuotaLimits).mockReturnValue({
      data: { items: limits },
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
  });

  it('shows the default, override, effective limit and usage in one row', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByRole('grid', { name: 'Tenant quota overrides' })).toBeInTheDocument();
    expect(screen.getByText('10 cores')).toBeInTheDocument();
    expect(screen.getByText('24 cores')).toBeInTheDocument();
    expect(screen.getByText('8 / 24 cores')).toBeInTheDocument();
    expect(screen.getByText('OK')).toBeInTheDocument();
  });

  it('hides overrides of a disabled service tier', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.queryByText('Bare metal (Worker X)')).not.toBeInTheDocument();
  });
});
