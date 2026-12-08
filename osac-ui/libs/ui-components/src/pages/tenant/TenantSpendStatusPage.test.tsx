import { QueryClient } from '@tanstack/react-query';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { TenantSpendStatusPage } from './TenantSpendStatusPage';
import { spendStatusQueryKey } from '../../api/v1/spend-status';
import { renderWithProviders } from '../../test-utils/TestProviders';

const seededClient = () => {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        staleTime: Infinity,
        refetchOnMount: false,
        refetchOnWindowFocus: false,
        refetchInterval: false,
      },
    },
  });
  queryClient.setQueryData(spendStatusQueryKey('tenant-1'), {
    tenant: 'tenant-1',
    funding_mode: 'SPEND_FUNDING_MODE_PREPAID_WALLET',
    balance: { amount: '18.40', currency: 'USD' },
    ceiling: { amount: '100.00', currency: 'USD' },
    remaining_percentage: '18.4',
    remaining_percentage_source: 'SPEND_VALUE_SOURCE_DERIVED',
    status: 'SPEND_STATE_LOW',
    provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE',
    retrieved_at: '2026-12-09T10:00:00Z',
    staleness: '2.000s',
  });
  return queryClient;
};

describe('TenantSpendStatusPage', () => {
  it("shows the tenant's own balance and remaining funds", () => {
    renderWithProviders(<TenantSpendStatusPage />, {
      queryClient: seededClient(),
      session: { role: 'tenant-admin', tenantId: 'tenant-1' },
    });

    expect(screen.getByRole('heading', { name: 'Spend status', level: 1 })).toBeInTheDocument();
    expect(
      screen.getByText('Your balance and remaining funds, read live from the billing provider.'),
    ).toBeInTheDocument();
    expect(screen.getByText('18.40 USD')).toBeInTheDocument();
    expect(screen.getByText('18.4% (derived)')).toBeInTheDocument();
    expect(screen.getByText('Low')).toBeInTheDocument();
    expect(screen.getByText('2.0 s ago')).toBeInTheDocument();
  });

  it('shows the unknown state with its reason', () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false, staleTime: Infinity, refetchOnMount: false },
      },
    });
    queryClient.setQueryData(spendStatusQueryKey('tenant-1'), {
      tenant: 'tenant-1',
      status: 'SPEND_STATE_UNKNOWN',
      unknown_reason: 'SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE',
      provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN',
    });
    renderWithProviders(<TenantSpendStatusPage />, {
      queryClient,
      session: { role: 'tenant-admin', tenantId: 'tenant-1' },
    });

    expect(screen.getByText('Spend status is unknown')).toBeInTheDocument();
    expect(screen.getByText('The billing provider could not be reached.')).toBeInTheDocument();
    expect(screen.queryByText('Funded')).not.toBeInTheDocument();
  });

  it('explains that a tenant is required when the session has none', () => {
    renderWithProviders(<TenantSpendStatusPage />, {
      session: { role: 'tenant-admin', tenantId: '' },
    });

    expect(screen.getByText('No tenant is selected')).toBeInTheDocument();
    expect(screen.getByText('A tenant is required to read the spend status.')).toBeInTheDocument();
  });
});
