import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import BillingAssignmentErrorAlert from './BillingAssignmentErrorAlert';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('BillingAssignmentErrorAlert', () => {
  it('shows a backend error as returned', () => {
    renderWithProviders(
      <BillingAssignmentErrorAlert
        alert={{ variant: 'danger', error: new Error('backend message') }}
      />,
    );

    expect(screen.getByText('Billing assignment failed')).toBeInTheDocument();
    expect(screen.getByText('backend message').closest('[aria-live="polite"]')).not.toBeNull();
  });

  it('shows client-side outcomes as warning alerts', () => {
    renderWithProviders(
      <BillingAssignmentErrorAlert
        alert={{
          variant: 'warning',
          title: 'Billing assignment changed',
          message: 'The assignment changed. Review the current assignment and try again.',
        }}
      />,
    );

    expect(screen.getByText('Billing assignment changed')).toBeInTheDocument();
    expect(
      screen
        .getByText('The assignment changed. Review the current assignment and try again.')
        .closest('[aria-live="polite"]'),
    ).not.toBeNull();
  });
});
