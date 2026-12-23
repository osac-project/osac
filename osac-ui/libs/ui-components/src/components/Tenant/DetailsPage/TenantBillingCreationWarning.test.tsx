import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import TenantBillingCreationWarning from './TenantBillingCreationWarning';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('TenantBillingCreationWarning', () => {
  it('explains a pending assignment and links to Administration > Billing', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'pending',
          message: 'The provider reported that this assignment needs verification.',
        }}
        tenantId="tenant-1"
      />,
    );

    expect(
      screen.getByText('Tenant saved, but the billing assignment is pending'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('The provider reported that this assignment needs verification.'),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        'Open Administration > Billing to review or complete the pending assignment.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Administration > Billing' })).toHaveAttribute(
      'href',
      '/admin/billing',
    );
  });

  it('says what failed and where to review a failed assignment', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'failed',
          message: 'The billing provider reported that this assignment failed.',
        }}
        tenantId="tenant-1"
      />,
    );

    expect(screen.getByText('Tenant saved, but the billing assignment failed')).toBeInTheDocument();
    expect(
      screen.getByText('The billing provider reported that this assignment failed.'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('Open Administration > Billing to review the failed assignment.'),
    ).toBeInTheDocument();
  });

  it('shows the lost billing ID and links to the tenant billing step and Billing', () => {
    renderWithProviders(
      <TenantBillingCreationWarning
        warning={{
          state: 'failed',
          message: 'The provider refused the link. The restore was refused.',
          unrestoredExternalBillingId: 'A00078421',
        }}
        tenantId="tenant-1"
      />,
    );

    expect(
      screen.getByText('Tenant saved, but its external billing ID was not restored'),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        'The billing account could not be linked, and external billing ID A00078421 was not restored.',
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        'Edit the tenant and enter the external billing ID again in the Billing step.',
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText('The provider refused the link. The restore was refused.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Edit tenant billing' })).toHaveAttribute(
      'href',
      '/admin/tenants/tenant-1/edit?step=billing',
    );
    expect(screen.getByRole('link', { name: 'Administration > Billing' })).toHaveAttribute(
      'href',
      '/admin/billing',
    );
  });
});
