import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import SpendStatusCard from './SpendStatusCard';
import type { SpendStatus } from '../../api/v1/spend-status';
import { renderWithProviders } from '../../test-utils/TestProviders';

const funded: SpendStatus = {
  scope: 'SPEND_STATUS_SCOPE_TENANT',
  tenant: 'tenant1',
  funding_mode: 'SPEND_FUNDING_MODE_PREPAID_WALLET',
  balance: { amount: '120.50', currency: 'USD' },
  ceiling: { amount: '300.00', currency: 'USD' },
  remaining_percentage: '40.166666',
  remaining_percentage_source: 'SPEND_VALUE_SOURCE_DERIVED',
  state: 'SPEND_STATE_FUNDED',
  provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE',
  retrieved_at: '2026-12-09T10:00:00Z',
  staleness: '1.500s',
};

const renderCard = (status: SpendStatus) =>
  renderWithProviders(<SpendStatusCard status={status} />);

describe('SpendStatusCard', () => {
  it('shows the funded tenant balance, remaining funds and freshness', () => {
    renderCard(funded);

    expect(screen.getByRole('article', { name: 'Spend status' })).toBeInTheDocument();
    expect(screen.getByText('tenant1')).toBeInTheDocument();
    expect(screen.getByText('Prepaid wallet')).toBeInTheDocument();
    expect(screen.getByText('120.50 USD')).toBeInTheDocument();
    expect(screen.getByText('300.00 USD')).toBeInTheDocument();
    expect(screen.getByText('40.166666% (derived)')).toBeInTheDocument();
    expect(screen.getByText('Funded')).toBeInTheDocument();
    expect(screen.getByText('Eligible')).toBeInTheDocument();
    expect(screen.getByText('1.5 s ago')).toBeInTheDocument();
    expect(screen.getAllByText('Provider')).toHaveLength(5);
    expect(screen.getAllByText('Derived')).toHaveLength(2);
    expect(screen.queryByText('Spend status is unknown')).not.toBeInTheDocument();
  });

  it('renders a provider-reported percentage without the derived marker', () => {
    renderCard({
      ...funded,
      remaining_percentage: '42.85',
      remaining_percentage_source: 'SPEND_VALUE_SOURCE_PROVIDER',
    });

    expect(screen.getByText('42.85%')).toBeInTheDocument();
    expect(screen.queryByText('42.85% (derived)')).not.toBeInTheDocument();
  });

  it('renders a depleted balance as a provider-reported zero, not as unknown', () => {
    renderCard({
      ...funded,
      balance: { amount: '0.00', currency: 'USD' },
      remaining_percentage: '0',
      remaining_percentage_source: 'SPEND_VALUE_SOURCE_PROVIDER',
      state: 'SPEND_STATE_DEPLETED',
      provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE',
    });

    expect(screen.getByText('0.00 USD')).toBeInTheDocument();
    expect(screen.getByText('Depleted')).toBeInTheDocument();
    expect(screen.getByText('Not eligible')).toBeInTheDocument();
    expect(screen.queryByText('Spend status is unknown')).not.toBeInTheDocument();
  });

  it('shows an unknown answer with its reason and never as zero or funded', () => {
    renderCard({
      tenant: 'tenant1',
      state: 'SPEND_STATE_UNKNOWN',
      unknown_reason: 'SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT',
      provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN',
    });

    expect(screen.getByText('Spend status is unknown')).toBeInTheDocument();
    expect(screen.getByText('The tenant has no active billing account.')).toBeInTheDocument();
    expect(screen.getAllByText('Unknown')).toHaveLength(2);
    expect(screen.getAllByText('Not provided')).toHaveLength(5);
    expect(screen.queryByText('Provider')).not.toBeInTheDocument();
    expect(screen.getAllByText('Derived')).toHaveLength(2);
    expect(screen.queryByText('Funded')).not.toBeInTheDocument();
    expect(screen.queryByText('0 USD')).not.toBeInTheDocument();
    expect(screen.queryByText('0.00 USD')).not.toBeInTheDocument();
  });

  it('marks a provider-reported unknown state as provider data', () => {
    renderCard({
      tenant: 'tenant1',
      state: 'SPEND_STATE_UNKNOWN',
      unknown_reason: 'SPEND_UNKNOWN_REASON_PROVIDER_REPORTED',
      provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN',
    });

    expect(screen.getByText('Provider')).toBeInTheDocument();
    expect(screen.getByText('Derived')).toBeInTheDocument();
  });
});
