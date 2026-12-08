import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { QuotaScope, QuotaThresholdSchema, ServiceTier } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaThresholdsTable from './QuotaThresholdsTable';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/v1/quota', () => ({
  useQuotaThresholds: vi.fn(),
  useCreateQuotaThreshold: vi.fn(),
  useUpdateQuotaThreshold: vi.fn(),
  useDeleteQuotaThreshold: vi.fn(),
  useEnabledQuotaServices: vi.fn(),
}));

const thresholds = [
  create(QuotaThresholdSchema, {
    id: 'threshold-vcpus',
    metadata: { name: 'compute-vcpus', tenant: 'tenant1', project: '' },
    spec: { dimension: 'compute.vcpus', percent: 75, scope: QuotaScope.TENANT },
  }),
  create(QuotaThresholdSchema, {
    id: 'threshold-hosts',
    metadata: { name: 'bare-metal', tenant: 'tenant1', project: '' },
    spec: {
      dimension: 'bare_metal.instances.worker-x',
      percent: 90,
      scope: QuotaScope.TENANT,
    },
  }),
];

const renderTable = (enabledServices: ServiceTier[]) => {
  vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue(enabledServices);
  return render(
    <TestProviders>
      <QuotaThresholdsTable tenant="tenant1" />
    </TestProviders>,
  );
};

describe('QuotaThresholdsTable', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(quotaApi.useQuotaThresholds).mockReturnValue({
      data: { items: thresholds },
      isLoading: false,
      error: undefined,
    } as never);
    vi.mocked(quotaApi.useCreateQuotaThreshold).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
    } as never);
    vi.mocked(quotaApi.useUpdateQuotaThreshold).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
    } as never);
    vi.mocked(quotaApi.useDeleteQuotaThreshold).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
    } as never);
  });

  it('lists every configured threshold as a table row', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByRole('grid', { name: 'Quota warning thresholds' })).toBeInTheDocument();
    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('75% of limit')).toBeInTheDocument();
    expect(screen.getByText('Bare metal (Worker X)')).toBeInTheDocument();
    expect(screen.getByText('90% of limit')).toBeInTheDocument();
  });

  it('hides the thresholds of a disabled service tier', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.queryByText('Bare metal (Worker X)')).not.toBeInTheDocument();
  });

  it('shows the standard empty state when no threshold is configured', () => {
    vi.mocked(quotaApi.useQuotaThresholds).mockReturnValue({
      data: { items: [] },
      isLoading: false,
      error: undefined,
    } as never);
    renderTable([]);

    expect(
      screen.getByRole('heading', { name: 'No warning thresholds found' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Set warning threshold' })).toBeInTheDocument();
  });
});
