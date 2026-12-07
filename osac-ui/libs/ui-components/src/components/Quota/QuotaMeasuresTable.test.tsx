import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { QuotaUsageDimensionSchema } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaMeasuresTable from './QuotaMeasuresTable';

describe('QuotaMeasuresTable', () => {
  it('lists every measure with its usage and status', () => {
    render(
      <TestProviders>
        <QuotaMeasuresTable
          dimensions={[
            create(QuotaUsageDimensionSchema, {
              dimension: 'compute.vcpus',
              usage: 52n,
              limit: 64n,
            }),
            create(QuotaUsageDimensionSchema, {
              dimension: 'compute.memory_gib',
              usage: 10n,
              limit: 100n,
            }),
          ]}
        />
      </TestProviders>,
    );

    expect(screen.getByText('All measures')).toBeInTheDocument();
    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.getByText('52 / 64 cores')).toBeInTheDocument();
    expect(screen.getByText('Near limit')).toBeInTheDocument();
    expect(screen.getByText('Memory')).toBeInTheDocument();
    expect(screen.getByText('10 / 100 GiB')).toBeInTheDocument();
    expect(screen.getByText('OK')).toBeInTheDocument();
  });
});
