import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantBillingAssignmentStatusSchema,
} from '@osac/types/private';

import TenantBillingReassignmentConfirmation from './TenantBillingReassignmentConfirmation';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('TenantBillingReassignmentConfirmation', () => {
  it('explains the interval change and shows the current interval and assignment state', async () => {
    const onCancel = vi.fn();
    const onConfirm = vi.fn();
    const { user } = renderWithProviders(
      <TenantBillingReassignmentConfirmation
        assignment={create(TenantBillingAssignmentSchema, {
          id: 'assignment-1',
          status: create(TenantBillingAssignmentStatusSchema, {
            connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
            effectiveFromTimestamp: timestampFromDate(new Date('2025-01-01T00:00:00Z')),
          }),
        })}
        isSubmitting={false}
        onCancel={onCancel}
        onConfirm={onConfirm}
      />,
    );

    expect(
      screen.getByRole('heading', { name: 'Confirm billing account reassignment' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('The current billing interval closes and a new interval starts now.'),
    ).toBeInTheDocument();
    expect(screen.getByText('Effective interval')).toBeInTheDocument();
    expect(screen.getByText(/Current/)).toBeInTheDocument();
    expect(screen.getByText('Billing connected')).toBeInTheDocument();
    expect(screen.queryByText('Billing account')).not.toBeInTheDocument();
    expect(screen.getByRole('time')).toHaveAttribute('dateTime', '2025-01-01T00:00:00.000Z');

    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveAttribute('aria-describedby', 'tenant-billing-reassignment-description');
    expect(dialog).toHaveAccessibleDescription(
      'The current billing interval closes and a new interval starts now.',
    );

    const cancelButton = within(dialog).getByRole('button', { name: 'Cancel' });
    await waitFor(() => expect(cancelButton).toHaveFocus());

    await user.click(cancelButton);
    expect(onCancel).toHaveBeenCalledOnce();
    await user.click(screen.getByRole('button', { name: 'Confirm reassignment' }));
    expect(onConfirm).toHaveBeenCalledOnce();
  });

  it('shows the current account replaced by the selected one', () => {
    renderWithProviders(
      <TenantBillingReassignmentConfirmation
        assignment={create(TenantBillingAssignmentSchema, {
          id: 'assignment-1',
          status: create(TenantBillingAssignmentStatusSchema, {
            connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
            effectiveFromTimestamp: timestampFromDate(new Date('2025-01-01T00:00:00Z')),
          }),
        })}
        currentAccountName="Current account"
        replacementAccountName="Replacement account"
        isSubmitting={false}
        onCancel={vi.fn()}
        onConfirm={vi.fn()}
      />,
    );

    expect(screen.getByText('Billing account')).toBeInTheDocument();
    const currentAccount = screen.getByText('Current account');
    expect(currentAccount).toHaveClass('pf-v6-u-text-color-subtle');
    expect(currentAccount).toHaveStyle({ textDecoration: 'line-through' });
    const replacementAccount = screen.getByText('Replacement account');
    expect(replacementAccount.tagName).toBe('STRONG');
    expect(replacementAccount.closest('dd')).toHaveTextContent(
      'Current account → Replacement account',
    );
  });
});
