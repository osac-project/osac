import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { QuotaUsageDimensionSchema } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaAttention from './QuotaAttention';

const dimension = (id: string, usage: number, limit: number) =>
  create(QuotaUsageDimensionSchema, {
    dimension: id,
    usage: BigInt(usage),
    limit: BigInt(limit),
  });

describe('QuotaAttention', () => {
  it('shows only the dimensions that need attention', () => {
    render(
      <TestProviders>
        <QuotaAttention
          dimensions={[
            dimension('compute.vcpus', 52, 64),
            dimension('compute.gpu.nvidia.com/H100', 2, 2),
            dimension('storage.local.gib', 12, 8),
            dimension('compute.memory_gib', 10, 100),
          ]}
        />
      </TestProviders>,
    );

    expect(screen.getByText('Needs attention (3)')).toBeInTheDocument();
    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('Near limit')).toBeInTheDocument();
    expect(screen.getByText('Critical')).toBeInTheDocument();
    expect(screen.getByText('Over limit')).toBeInTheDocument();
    expect(screen.queryByText('Memory')).not.toBeInTheDocument();
  });

  it('renders nothing when every dimension is healthy', () => {
    const { container } = render(
      <TestProviders>
        <QuotaAttention dimensions={[dimension('compute.vcpus', 2, 64)]} />
      </TestProviders>,
    );
    expect(container).toBeEmptyDOMElement();
  });
});
