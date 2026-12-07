import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { QuotaUsageDimensionSchema } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaUsageGrid from './QuotaUsageGrid';

describe('QuotaUsageGrid', () => {
  it('renders usage against the effective limit', () => {
    render(
      <TestProviders>
        <QuotaUsageGrid
          dimensions={[
            create(QuotaUsageDimensionSchema, {
              dimension: 'compute.vcpus',
              limit: 64n,
              usage: 52n,
            }),
            create(QuotaUsageDimensionSchema, {
              dimension: 'images.count',
              limit: 10n,
              usage: 0n,
            }),
          ]}
        />
      </TestProviders>,
    );

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('52 of 64 cores')).toBeInTheDocument();
    expect(screen.getByText('Uploaded images')).toBeInTheDocument();
    expect(screen.getByText('0 of 10 images')).toBeInTheDocument();
  });

  it('shows a blocked dimension with no limit', () => {
    render(
      <TestProviders>
        <QuotaUsageGrid
          dimensions={[
            create(QuotaUsageDimensionSchema, {
              dimension: 'compute.vcpus',
              limit: 0n,
              usage: 0n,
            }),
          ]}
        />
      </TestProviders>,
    );

    expect(screen.getAllByText('Blocked').length).toBeGreaterThan(0);
    expect(screen.getByText('0 cores used — limit 0, new usage is refused')).toBeInTheDocument();
  });
});
