import { create } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { BillingAccountSchema, BillingAccountState } from '@osac/types/private';

import BillingAccountsTable from './BillingAccountsTable';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('BillingAccountsTable', () => {
  it('shows the external ID of each account in the accounts table', () => {
    const accounts = [
      create(BillingAccountSchema, {
        id: 'account-a',
        status: {
          displayName: 'Named account',
          state: BillingAccountState.ACTIVE,
          externalBillingAccountId: 'native-id-a',
        },
      }),
      create(BillingAccountSchema, {
        id: 'account-b',
        status: {
          displayName: 'Another account',
          state: BillingAccountState.ACTIVE,
          externalBillingAccountId: 'native-id-b',
        },
      }),
    ];
    renderWithProviders(<BillingAccountsTable accounts={accounts} />);

    const table = screen.getByRole('grid', { name: 'Billing accounts' });
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((header) => header.textContent),
    ).toEqual(['Billing account', 'External ID', 'Status', 'Base currency']);
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getAllByRole('cell')[1]).toHaveTextContent('native-id-a');
    expect(within(rows[1]).getAllByRole('cell')[1]).toHaveTextContent('native-id-b');
  });
});
