import { create } from '@bufbuild/protobuf';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  QuotaUsageDimensionSchema,
  QuotaUsageProjectSchema,
  QuotaUsageReportSchema,
  ServiceTier,
} from '@osac/types';
import { quotaDimensionCatalog } from '@osac/ui-components/components/Quota/quotaDimensions';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import TenantQuotasPage from './TenantQuotasPage';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/v1/quota', () => ({
  useEnabledQuotaServices: vi.fn(),
  usePendingQuotaLimitRequests: vi.fn(),
  useQuotaDimensions: vi.fn(),
  useQuotaUsage: vi.fn(),
  enabledQuotaLimitRequestsFilter: vi.fn(() => undefined),
  useUpdateQuotaLimitRequest: vi.fn(),
  useDeleteQuotaLimitRequest: vi.fn(),
  useQuotaLimits: vi.fn(),
  useQuotaDefaults: vi.fn(),
  useQuotaThresholds: vi.fn(),
  useCreateQuotaLimit: vi.fn(),
  useUpdateQuotaLimit: vi.fn(),
  useDeleteQuotaLimit: vi.fn(),
  useCreateQuotaLimitRequest: vi.fn(),
  useSaveTenantThreshold: vi.fn(),
  useDeleteQuotaThreshold: vi.fn(),
}));

const dimension = (id: string, limit: number, usage: number) =>
  create(QuotaUsageDimensionSchema, { dimension: id, limit: BigInt(limit), usage: BigInt(usage) });

const usage = create(QuotaUsageReportSchema, {
  tenant: 'tenant1',
  dimensions: [
    dimension('compute.vcpus', 20, 0),
    dimension('compute.memory_gib', 100, 0),
    // Usage without a limit: shown in the ceiling, but not a threshold target.
    dimension('storage.volumes', 0, 4),
  ],
  projects: [create(QuotaUsageProjectSchema, { project: 'storefront', dimensions: [] })],
});

const mocked = <T,>(value: T) => value as never;

const setupMocks = () => {
  vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue([
    ServiceTier.CAAS,
    ServiceTier.VMAAS,
    ServiceTier.BMAAS,
  ]);
  vi.mocked(quotaApi.useQuotaDimensions).mockReturnValue(quotaDimensionCatalog());
  vi.mocked(quotaApi.useQuotaUsage).mockReturnValue(
    mocked({ data: usage, isLoading: false, error: undefined }),
  );
  vi.mocked(quotaApi.usePendingQuotaLimitRequests).mockReturnValue(
    mocked({ data: { items: [], total: 0 } }),
  );
  vi.mocked(quotaApi.useQuotaLimits).mockReturnValue(
    mocked({ data: { items: [] }, isLoading: false, isPlaceholderData: false, error: undefined }),
  );
  vi.mocked(quotaApi.useQuotaDefaults).mockReturnValue(
    mocked({ data: { items: [] }, isLoading: false, error: undefined }),
  );
  vi.mocked(quotaApi.useQuotaThresholds).mockReturnValue(
    mocked({ data: { items: [] }, isLoading: false, error: undefined }),
  );
  vi.mocked(quotaApi.useCreateQuotaLimit).mockReturnValue(
    mocked({ mutateAsync: vi.fn(), isPending: false }),
  );
  vi.mocked(quotaApi.useUpdateQuotaLimit).mockReturnValue(
    mocked({ mutateAsync: vi.fn(), isPending: false }),
  );
  vi.mocked(quotaApi.useDeleteQuotaLimit).mockReturnValue(
    mocked({ mutate: vi.fn(), reset: vi.fn(), isPending: false }),
  );
  vi.mocked(quotaApi.useUpdateQuotaLimitRequest).mockReturnValue(
    mocked({ mutateAsync: vi.fn(), isPending: false }),
  );
  vi.mocked(quotaApi.useDeleteQuotaLimitRequest).mockReturnValue(
    mocked({ mutate: vi.fn(), reset: vi.fn(), isPending: false }),
  );
  vi.mocked(quotaApi.useCreateQuotaLimitRequest).mockReturnValue(
    mocked({ mutateAsync: vi.fn(), isPending: false }),
  );
  vi.mocked(quotaApi.useSaveTenantThreshold).mockReturnValue(
    mocked({ save: vi.fn(), isSaving: false }),
  );
  vi.mocked(quotaApi.useDeleteQuotaThreshold).mockReturnValue(
    mocked({ mutate: vi.fn(), reset: vi.fn(), isPending: false }),
  );
};

const renderPage = () =>
  render(
    <TestProviders session={{ role: 'tenant-admin', tenantId: 'tenant1' }}>
      <TenantQuotasPage />
    </TestProviders>,
  );

describe('TenantQuotasPage', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    setupMocks();
  });

  it('shows every ceiling dimension on the Projects tab', async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole('tab', { name: 'Projects' }));
    const grid = await screen.findByRole('grid', { name: 'Project quota limits' });

    expect(within(grid).getByText('100 GiB')).toBeInTheDocument();
    expect(within(grid).getByText('0 / 20 cores')).toBeInTheDocument();
  });

  it('offers a warning threshold only for a dimension with a limit', async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole('tab', { name: 'Thresholds' }));
    const grid = await screen.findByRole('grid', { name: 'Quota warning thresholds' });

    expect(within(grid).getByText('vCPUs')).toBeInTheDocument();
    expect(within(grid).getByText('Memory')).toBeInTheDocument();
    expect(within(grid).queryByText('Volumes')).not.toBeInTheDocument();
  });
});
