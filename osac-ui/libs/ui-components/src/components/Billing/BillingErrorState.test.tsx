import { Code, ConnectError } from '@connectrpc/connect';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import BillingErrorState from './BillingErrorState';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('BillingErrorState', () => {
  it('explains that the caller may not view billing data', () => {
    renderWithProviders(
      <BillingErrorState
        title="Billing accounts"
        error={new ConnectError('denied', Code.PermissionDenied)}
      />,
    );

    expect(screen.getByText('Billing accounts')).toBeInTheDocument();
    expect(
      screen.getByText('You do not have permission to view billing accounts.'),
    ).toBeInTheDocument();
  });

  it('explains an unavailable billing provider', () => {
    renderWithProviders(
      <BillingErrorState
        title="Billing accounts"
        error={new ConnectError('down', Code.Unavailable)}
      />,
    );

    expect(
      screen.getByText('The billing provider is unavailable. Try again later.'),
    ).toBeInTheDocument();
  });

  it('uses a generic explanation for unexpected failures', () => {
    renderWithProviders(<BillingErrorState title="Billing accounts" error={new Error('boom')} />);

    expect(
      screen.getByText('Billing data could not be loaded. Try again later.'),
    ).toBeInTheDocument();
  });
});
