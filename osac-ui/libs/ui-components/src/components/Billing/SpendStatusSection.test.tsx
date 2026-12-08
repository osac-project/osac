import { QueryClient } from '@tanstack/react-query';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import SpendStatusSection from './SpendStatusSection';
import { spendStatusQueryKey } from '../../api/v1/spend-status';
import { renderWithProviders } from '../../test-utils/TestProviders';

const tenants = [
  { id: 'tenant-1', name: 'Tenant One' },
  { id: 'tenant-2', name: 'Tenant Two' },
];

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
    funding_mode: 'SPEND_FUNDING_MODE_POSTPAID_BUDGET',
    balance: { amount: '75.00', currency: 'EUR' },
    ceiling: { amount: '500.00', currency: 'EUR' },
    remaining_percentage: '15.00',
    remaining_percentage_source: 'SPEND_VALUE_SOURCE_PROVIDER',
    status: 'SPEND_STATE_LOW',
    provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE',
    staleness: '0.250s',
  });
  return queryClient;
};

describe('SpendStatusSection', () => {
  it('asks for a tenant instead of reading every tenant up front', () => {
    renderWithProviders(<SpendStatusSection tenants={tenants} />);

    expect(screen.getByRole('heading', { name: 'Spend status' })).toBeInTheDocument();
    expect(screen.getByText('Select a tenant to read its spend status.')).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: 'Select a tenant for spend status' }),
    ).toHaveTextContent('Select a tenant');
  });

  it('lists the tenants and shows the selected one', async () => {
    const user = userEvent.setup();
    renderWithProviders(<SpendStatusSection tenants={tenants} />);

    await user.click(screen.getByRole('button', { name: 'Select a tenant for spend status' }));
    expect(screen.getByRole('option', { name: 'Tenant Two' })).toBeInTheDocument();
  });

  it('renders the selected tenant status', async () => {
    const user = userEvent.setup();
    renderWithProviders(<SpendStatusSection tenants={tenants} />, {
      queryClient: seededClient(),
    });

    await user.click(screen.getByRole('button', { name: 'Select a tenant for spend status' }));
    await user.click(screen.getByRole('option', { name: 'Tenant One' }));

    expect(
      screen.getByRole('button', { name: 'Select a tenant for spend status' }),
    ).toHaveTextContent('Tenant One');
    expect(await screen.findByText('75.00 EUR')).toBeInTheDocument();
    expect(screen.getByText('Low')).toBeInTheDocument();
    expect(screen.getByText('Postpaid budget')).toBeInTheDocument();
    expect(screen.getByText('0.3 s ago')).toBeInTheDocument();
  });
});
