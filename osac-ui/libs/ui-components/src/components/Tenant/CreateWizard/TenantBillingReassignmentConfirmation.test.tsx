import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { screen, within } from '@testing-library/react';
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
    expect(screen.getByRole('time')).toHaveAttribute('dateTime', '2025-01-01T00:00:00.000Z');

    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    expect(onCancel).toHaveBeenCalledOnce();
    await user.click(screen.getByRole('button', { name: 'Confirm reassignment' }));
    expect(onConfirm).toHaveBeenCalledOnce();
  });
});
