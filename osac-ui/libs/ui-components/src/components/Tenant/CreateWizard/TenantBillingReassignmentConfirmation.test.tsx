import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantBillingAssignmentStatusSchema,
} from '@osac/types/private';

import TenantBillingReassignmentConfirmation, {
  pendingReassignment,
} from './TenantBillingReassignmentConfirmation';
import type { TenantValues } from './values';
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

const values = (overrides: Partial<TenantValues> = {}): TenantValues => ({
  name: 'acme-corp',
  primaryDomain: 'acme.example.com',
  additionalDomains: [],
  externalBillingId: '',
  billingChoice: 'link',
  billingProvider: 'm360',
  billingAccountId: 'account-2',
  billingAccountName: 'Second account',
  ...overrides,
});

const assignment = {
  id: 'assignment-1',
  spec: { billingAccount: { id: 'account-1' } },
} as TenantBillingAssignment;

const originalValues = values({ billingChoice: 'link', billingAccountId: 'account-1' });

describe('pendingReassignment', () => {
  it('asks before replacing the account of an assigned tenant', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'available',
        values: values(),
        originalValues,
      }),
    ).toBe(assignment);
  });

  it('ignores the default choice when the account stays the same', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'available',
        values: values({ billingAccountId: 'account-1' }),
        originalValues,
      }),
    ).toBeUndefined();
  });

  it('ignores a save that keeps billing for later', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'available',
        values: values({ billingChoice: 'later' }),
        originalValues,
      }),
    ).toBeUndefined();
  });

  it('ignores the account choice when the billing step is not available', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'assignment-error',
        values: values(),
        originalValues,
      }),
    ).toBeUndefined();
  });

  it('never asks while registering a tenant', () => {
    expect(
      pendingReassignment({
        isEdit: false,
        currentAssignment: undefined,
        stepMode: 'available',
        values: values(),
        originalValues,
      }),
    ).toBeUndefined();
  });
});
