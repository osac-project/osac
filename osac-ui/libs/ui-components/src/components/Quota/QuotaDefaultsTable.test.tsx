import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { QuotaDefaultLimitSchema, ServiceTier } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaDefaultsTable from './QuotaDefaultsTable';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/v1/quota', () => ({
  useQuotaDefaults: vi.fn(),
  useCreateQuotaDefaultLimit: vi.fn(),
  useUpdateQuotaDefaultLimit: vi.fn(),
  useDeleteQuotaDefaultLimit: vi.fn(),
  useEnabledQuotaServices: vi.fn(),
}));

const defaults = [
  create(QuotaDefaultLimitSchema, {
    id: 'default-vcpus',
    metadata: { name: 'compute-vcpus' },
    spec: { dimension: 'compute.vcpus', value: 24n },
  }),
  create(QuotaDefaultLimitSchema, {
    id: 'default-hosts',
    metadata: { name: 'bare-metal' },
    spec: { dimension: 'bare_metal.instances.worker-x', value: 4n },
  }),
];

const renderTable = (enabledServices: ServiceTier[]) => {
  vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue(enabledServices);
  return render(
    <TestProviders>
      <QuotaDefaultsTable />
    </TestProviders>,
  );
};

describe('QuotaDefaultsTable', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(quotaApi.useQuotaDefaults).mockReturnValue({
      data: { items: defaults },
      isLoading: false,
      error: undefined,
    } as never);
    vi.mocked(quotaApi.useCreateQuotaDefaultLimit).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
    } as never);
    vi.mocked(quotaApi.useUpdateQuotaDefaultLimit).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
    } as never);
    vi.mocked(quotaApi.useDeleteQuotaDefaultLimit).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
    } as never);
  });

  it('lists every configured default as a table row', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByRole('grid', { name: 'Default quota limits' })).toBeInTheDocument();
    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('24 cores')).toBeInTheDocument();
    expect(screen.getByText('Bare metal (Worker X)')).toBeInTheDocument();
    expect(screen.getByText('4 hosts')).toBeInTheDocument();
  });

  it('hides the defaults of a disabled service tier', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.queryByText('Bare metal (Worker X)')).not.toBeInTheDocument();
  });

  it('shows the catalog rows as unset when no default is configured', () => {
    vi.mocked(quotaApi.useQuotaDefaults).mockReturnValue({
      data: { items: [] },
      isLoading: false,
      error: undefined,
    } as never);
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getAllByText('Not set (0)').length).toBeGreaterThan(0);
    expect(screen.getByRole('button', { name: 'Set default limit' })).toBeInTheDocument();
  });
});
