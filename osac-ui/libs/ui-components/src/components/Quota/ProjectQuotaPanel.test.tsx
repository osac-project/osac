import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  QuotaUsage,
  QuotaUsageDimensionSchema,
  QuotaUsageProjectSchema,
  QuotaUsageReportSchema,
  ServiceTier,
} from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import ProjectQuotaPanel from './ProjectQuotaPanel';

vi.mock('@osac/ui-components/api/use-resource', () => ({
  useGetResource: vi.fn(),
}));

const dimension = (id: string, limit: number, usage: number) =>
  create(QuotaUsageDimensionSchema, {
    dimension: id,
    limit: BigInt(limit),
    usage: BigInt(usage),
  });

const report = create(QuotaUsageReportSchema, {
  tenant: 'tenant1',
  dimensions: [
    dimension('compute.vcpus', 20, 0),
    dimension('compute.memory_gib', 100, 0),
    dimension('bare_metal.instances.worker-x', 4, 0),
  ],
  projects: [
    create(QuotaUsageProjectSchema, { project: 'empty', dimensions: [] }),
    create(QuotaUsageProjectSchema, { project: 'storefront', dimensions: [] }),
    create(QuotaUsageProjectSchema, {
      project: 'storefront.api',
      dimensions: [dimension('compute.vcpus', 20, 2)],
    }),
    create(QuotaUsageProjectSchema, {
      project: 'orders',
      dimensions: [dimension('compute.vcpus', 10, 4)],
    }),
  ],
});

let currentEnabledServices: ServiceTier[] = [];

const renderPanel = (projectName: string, enabledServices: ServiceTier[]) => {
  currentEnabledServices = enabledServices;
  return render(
    <TestProviders apiFixtures={{ enabledServices }}>
      <ProjectQuotaPanel projectName={projectName} />
    </TestProviders>,
  );
};

describe('ProjectQuotaPanel', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(useGetResource).mockImplementation(
      (service) =>
        ({
          data:
            service.typeName === QuotaUsage.typeName
              ? { report }
              : { enabledServices: currentEnabledServices },
          isLoading: false,
          error: undefined,
        }) as never,
    );
  });

  it('shows the inherited tenant ceilings for a project with no usage yet', () => {
    renderPanel('empty', [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByRole('grid', { name: 'Project quota usage' })).toBeInTheDocument();
    expect(screen.getByText('0 / 20 cores')).toBeInTheDocument();
    expect(screen.getByText('0 / 100 GiB')).toBeInTheDocument();
    expect(
      screen.queryByText('No quota dimensions are configured for this project.'),
    ).not.toBeInTheDocument();
  });

  it('counts a parent project subtree against the parent limit', () => {
    renderPanel('storefront', [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByText('2 / 20 cores')).toBeInTheDocument();
  });

  it('uses the project effective limit when the project has its own state', () => {
    renderPanel('orders', [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByText('4 / 10 cores')).toBeInTheDocument();
    expect(screen.getByText('0 / 100 GiB')).toBeInTheDocument();
  });

  it('hides the dimensions of a disabled service tier', () => {
    renderPanel('storefront', [ServiceTier.CAAS, ServiceTier.VMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.queryByText('Bare metal (Worker X)')).not.toBeInTheDocument();
  });
});
