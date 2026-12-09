import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { QuotaScope, QuotaThresholdSchema, ServiceTier } from '@osac/types';
import {
  useCreateResource,
  useDeleteResource,
  useListAllResources,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaThresholdsTable from './QuotaThresholdsTable';
import * as quotaApi from '../utils/useSaveTenantThreshold';

vi.mock('@osac/ui-components/api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@osac/ui-components/api/use-resource')>()),
  useListAllResources: vi.fn(),
  useCreateResource: vi.fn(),
  useUpdateResource: vi.fn(),
  useDeleteResource: vi.fn(),
}));

vi.mock('../utils/useSaveTenantThreshold', () => ({
  useSaveTenantThreshold: vi.fn(),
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

const suggested = ['compute.vcpus', 'compute.memory_gib', 'bare_metal.instances.worker-x'];

const renderTable = (enabledServices: ServiceTier[]) =>
  render(
    <TestProviders apiFixtures={{ enabledServices }}>
      <QuotaThresholdsTable tenant="tenant1" suggestedDimensions={suggested} />
    </TestProviders>,
  );

describe('QuotaThresholdsTable', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(useListAllResources).mockReturnValue({
      data: { items: thresholds },
      isLoading: false,
      error: undefined,
    } as never);
    vi.mocked(quotaApi.useSaveTenantThreshold).mockReturnValue({
      save: vi.fn(),
      isSaving: false,
    } as never);
    vi.mocked(useDeleteResource).mockReturnValue({
      mutate: vi.fn(),
      reset: vi.fn(),
      isPending: false,
    } as never);
    vi.mocked(useCreateResource).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
    } as never);
    vi.mocked(useUpdateResource).mockReturnValue({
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

  it('shows the default only for dimensions that already have a limit', () => {
    vi.mocked(useListAllResources).mockReturnValue({
      data: { items: [] },
      isLoading: false,
      error: undefined,
    } as never);
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('Memory')).toBeInTheDocument();
    expect(screen.getAllByText('80% of limit').length).toBeGreaterThan(0);
    expect(screen.getAllByText('Default').length).toBeGreaterThan(0);
    // A catalog dimension with no tenant limit cannot hold a threshold.
    expect(screen.queryByText('Public IPs')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Set warning threshold' })).toBeInTheDocument();
  });
});
