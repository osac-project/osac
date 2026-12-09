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
          error: {
            kind: 'unknown',
            reasonCode: 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED',
          },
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

  it('states that a refused reassignment left the billing account unchanged', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'failed',
          operation: 'reassigned',
          error: { kind: 'conflict', reasonCode: 'ACCOUNT_AMBIGUOUS' },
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
    expect(screen.getByText('Reason code: ACCOUNT_AMBIGUOUS')).toBeInTheDocument();
    expect(screen.queryByText('Billing account not linked')).not.toBeInTheDocument();
  });

  it('uses the safe conflict explanation without rendering a provider body or identifier', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'failed',
          error: { kind: 'conflict', reasonCode: 'BILLING_CORRELATION_ID_CONFLICT' },
        }}
      />,
    );

    expect(screen.getByText('Reason code: BILLING_CORRELATION_ID_CONFLICT')).toBeInTheDocument();
    expect(screen.getByText('Billing account not linked')).toBeInTheDocument();
    expect(
      screen.getByText(
        'The External ID set in the billing provider differs from the one stored in this console; neither side was changed. The value in the provider must equal the one shown for this account; this console does not provide a way to clear it.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText(/private provider body|external-id-secret/)).not.toBeInTheDocument();
  });
});
