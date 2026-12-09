import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import BillingAssignmentErrorAlert from './BillingAssignmentErrorAlert';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('BillingAssignmentErrorAlert', () => {
  it('shows the reason code and the explanation for a known failure', () => {
    renderWithProviders(
      <BillingAssignmentErrorAlert
        error={{ kind: 'conflict', reasonCode: 'ACCOUNT_ALREADY_BOUND' }}
      />,
    );

    expect(screen.getByText('Billing assignment failed')).toBeInTheDocument();
    expect(screen.getByText('Reason code: ACCOUNT_ALREADY_BOUND')).toBeInTheDocument();
    expect(
      screen.getByText(
        'This billing account is already linked to another tenant. The lists have been refreshed; choose a different account.',
      ),
    ).toBeInTheDocument();
  });

  it('falls back to the error kind when no reason code is present', () => {
    renderWithProviders(<BillingAssignmentErrorAlert error={{ kind: 'validation' }} />);

    expect(screen.queryByText(/Reason code:/)).not.toBeInTheDocument();
    expect(
      screen.getByText('Review the tenant and billing account selection, then try again.'),
    ).toBeInTheDocument();
  });
});
