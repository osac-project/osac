import { Code, ConnectError } from '@connectrpc/connect';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import BillingErrorState from './BillingErrorState';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('BillingErrorState', () => {
  it('shows the backend error message', () => {
    renderWithProviders(
      <BillingErrorState
        title="Billing accounts"
        error={new ConnectError('backend raw message', Code.Unavailable)}
      />,
    );

    expect(screen.getByText('Billing accounts')).toBeInTheDocument();
    expect(screen.getByText('backend raw message')).toBeInTheDocument();
  });
});
