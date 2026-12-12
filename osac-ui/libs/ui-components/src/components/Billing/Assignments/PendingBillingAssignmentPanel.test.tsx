import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { BillingAccountSchema, TenantBillingAssignmentSchema } from '@osac/types/private';

import PendingBillingAssignmentPanel from './PendingBillingAssignmentPanel';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const assignment = create(TenantBillingAssignmentSchema, {
  id: 'assignment-a',
  metadata: { name: 'assignment-a', tenant: 'tenant-a' },
  spec: { billingAccount: { id: 'account-a' } },
});

describe('PendingBillingAssignmentPanel', () => {
  it('shows the native external ID the operator must set in the provider', () => {
    const account = create(BillingAccountSchema, {
      id: 'account-a',
      status: { externalBillingAccountId: 'native-42' },
    });
    renderWithProviders(
      <PendingBillingAssignmentPanel
        assignment={assignment}
        account={account}
        isSubmitting={false}
        onResubmit={vi.fn()}
      />,
    );

    expect(screen.getByText('Billing verification requires action')).toBeInTheDocument();
    expect(screen.getByText('BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED')).toBeInTheDocument();
    expect(screen.getByText('native-42')).toBeInTheDocument();
  });

  it('says the external ID is unavailable when the account is not loaded', () => {
    renderWithProviders(
      <PendingBillingAssignmentPanel
        assignment={assignment}
        isSubmitting={false}
        onResubmit={vi.fn()}
      />,
    );

    expect(screen.getByText('Not available')).toBeInTheDocument();
  });

  it('re-submits the assignment when the operator asks', async () => {
    const onResubmit = vi.fn();
    const { user } = renderWithProviders(
      <PendingBillingAssignmentPanel
        assignment={assignment}
        isSubmitting={false}
        onResubmit={onResubmit}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Re-submit assignment' }));

    expect(onResubmit).toHaveBeenCalledWith(assignment);
  });

  it('uses the tenant name in its accessible names and re-submits the assignment', async () => {
    const onResubmit = vi.fn();
    const { user } = renderWithProviders(
      <PendingBillingAssignmentPanel
        assignment={assignment}
        tenantName="Alpha tenant"
        isSubmitting={false}
        onResubmit={onResubmit}
      />,
    );

    expect(
      screen.getByRole('region', { name: 'Billing assignment remediation for Alpha tenant' }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Re-submit assignment for Alpha tenant' }));

    expect(onResubmit).toHaveBeenCalledWith(assignment);
  });

  it('disables the action while a re-submission is in flight', () => {
    renderWithProviders(
      <PendingBillingAssignmentPanel assignment={assignment} isSubmitting onResubmit={vi.fn()} />,
    );

    expect(screen.getByRole('button', { name: /Re-submit assignment/ })).toBeDisabled();
  });
});
