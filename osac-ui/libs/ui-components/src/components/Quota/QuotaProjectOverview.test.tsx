import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { QuotaUsageDimensionSchema, QuotaUsageProjectSchema } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaProjectOverview from './QuotaProjectOverview';

const project = (name: string, vcpus: number, used: number) =>
  create(QuotaUsageProjectSchema, {
    project: name,
    dimensions: [
      create(QuotaUsageDimensionSchema, {
        dimension: 'compute.vcpus',
        limit: BigInt(vcpus),
        usage: BigInt(used),
      }),
      create(QuotaUsageDimensionSchema, {
        dimension: 'compute.memory_gib',
        limit: 100n,
        usage: 40n,
      }),
    ],
  });

describe('QuotaProjectOverview', () => {
  it('shows one row per project with used, limit and percentage', () => {
    render(
      <TestProviders>
        <QuotaProjectOverview
          projects={[project('storefront', 6, 4), project('analytics', 10, 2)]}
        />
      </TestProviders>,
    );

    expect(screen.getByText('Projects overview')).toBeInTheDocument();
    expect(screen.getByText('storefront')).toBeInTheDocument();
    expect(screen.getByText('4 / 6')).toBeInTheDocument();
    expect(screen.getByText('analytics')).toBeInTheDocument();
    expect(screen.getByText('2 / 10')).toBeInTheDocument();
    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('Memory')).toBeInTheDocument();
    expect(screen.getByText('Overall')).toBeInTheDocument();
  });
});
