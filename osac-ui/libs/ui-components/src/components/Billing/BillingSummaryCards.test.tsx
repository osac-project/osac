import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import BillingSummaryCards from './BillingSummaryCards';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('BillingSummaryCards', () => {
  it('names the provider and shows both counts', () => {
    renderWithProviders(
      <BillingSummaryCards providerName="M360" activeAccountCount={3} linkedTenantCount={4} />,
    );

    expect(screen.getByText('Active M360 accounts')).toBeInTheDocument();
    expect(screen.getByText('3')).toBeInTheDocument();
    expect(screen.getByText('Linked OSAC tenants')).toBeInTheDocument();
    expect(screen.getByText('4')).toBeInTheDocument();
  });

  it('shows a placeholder while a count is still unknown', () => {
    renderWithProviders(<BillingSummaryCards providerName="M360" />);

    expect(screen.getAllByText('—')).toHaveLength(2);
  });
});
