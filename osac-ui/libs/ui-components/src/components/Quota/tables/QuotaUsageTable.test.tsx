import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { type QuotaUsageDimension, QuotaUsageDimensionSchema, ServiceTier } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaUsageTable from './QuotaUsageTable';

const dimension = (id: string, limit: number, usage: number): QuotaUsageDimension =>
  create(QuotaUsageDimensionSchema, {
    dimension: id,
    limit: BigInt(limit),
    usage: BigInt(usage),
  });

const dimensions = [
  dimension('compute.vcpus', 48, 8),
  dimension('bare_metal.instances.worker-x', 4, 1),
  dimension('storage.fast.gib', 0, 0),
];

const renderTable = (enabledServices: ServiceTier[]) =>
  render(
    <TestProviders apiFixtures={{ enabledServices }}>
      <QuotaUsageTable dimensions={dimensions} ariaLabel="Tenant quota ceiling" />
    </TestProviders>,
  );

describe('QuotaUsageTable', () => {
  it('shows the used and limit of every dimension', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('8 / 48 cores')).toBeInTheDocument();
    expect(screen.getByText('Bare metal (Worker X)')).toBeInTheDocument();
    expect(screen.getByText('1 / 4 hosts')).toBeInTheDocument();
  });

  it('marks a zero limit as blocked', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]);

    expect(screen.getByText('Fast capacity')).toBeInTheDocument();
    expect(screen.getByText('Blocked')).toBeInTheDocument();
  });

  it('hides dimensions whose service tier is disabled', () => {
    renderTable([ServiceTier.CAAS, ServiceTier.VMAAS]);

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.queryByText('Bare metal (Worker X)')).not.toBeInTheDocument();
  });
});
