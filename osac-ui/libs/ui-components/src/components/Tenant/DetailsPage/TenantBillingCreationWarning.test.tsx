import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import TenantBillingCreationWarning from './TenantBillingCreationWarning';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('TenantBillingCreationWarning', () => {
  it('keeps tenant-created success, explains pending billing, and links to Billing', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'pending',
          message:
            'The assignment needs provider-side verification. Follow the pending remediation on the Billing page.',
        }}
      />,
    );

    expect(screen.getByText('Tenant registered, but billing needs attention')).toBeInTheDocument();
    expect(
      screen.getByText('The tenant was created successfully and was not removed.'),
    ).toBeInTheDocument();
    expect(screen.getByText('Billing pending')).toBeInTheDocument();
    expect(
      screen.getByText(
        'An administrator can finish or re-submit this assignment from the Billing page.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Billing page' })).toHaveAttribute(
      'href',
      '/admin/billing',
    );
    expect(screen.queryByText(/external id/i)).not.toBeInTheDocument();
  });

  it('states that a refused reassignment left the billing account unchanged and shows its message', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'failed',
          operation: 'reassigned',
          message: 'The reassignment was rejected by the billing service.',
        }}
      />,
    );

    expect(
      screen.getByText('Tenant saved, but billing account was not reassigned'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('The tenant changes were saved. The billing account was not reassigned.'),
    ).toBeInTheDocument();
    expect(screen.getByText('Billing account not reassigned')).toBeInTheDocument();
    expect(
      screen.getByText('The reassignment was rejected by the billing service.'),
    ).toBeInTheDocument();
    expect(screen.queryByText('Billing account not linked')).not.toBeInTheDocument();
  });

  it('shows a backend error message as returned', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'failed',
          message: 'Backend returned this billing error.',
        }}
      />,
    );

    expect(screen.getByText('Billing account not linked')).toBeInTheDocument();
    expect(screen.getByText('Backend returned this billing error.')).toBeInTheDocument();
  });

  it('states that an unrestored billing ID was lost and how to put it back', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'failed',
          operation: 'updated',
          message: 'The restore was refused.',
          unrestoredExternalBillingId: 'A00078421',
        }}
      />,
    );

    expect(
      screen.getByText('Tenant saved, but the stored external billing ID was not restored'),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        'The billing account could not be linked or verified, and the stored external billing ID A00078421 was not put back.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByText('The restore was refused.')).toBeInTheDocument();
    expect(
      screen.getByText(
        'Restore the ID through the Fulfillment API before this tenant is billed, then check the assignment on the Billing page.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Billing page' })).toHaveAttribute(
      'href',
      '/admin/billing',
    );
    expect(screen.queryByText('Billing account not linked')).not.toBeInTheDocument();
  });
});
