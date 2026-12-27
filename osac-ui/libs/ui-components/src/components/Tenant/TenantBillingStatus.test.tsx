import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantSchema,
} from '@osac/types/private';

import TenantBillingStatus from './TenantBillingStatus';
import { makeTenantBilling } from '../../test-utils/tenantBillingFixture';
import { renderWithProviders } from '../../test-utils/TestProviders';

const tenant = create(TenantSchema, { id: 'tenant-a', metadata: { name: 'tenant-a' } });

const activeAccount = create(BillingAccountSchema, {
  id: 'account-a',
  status: { displayName: 'Harborline Capital', state: BillingAccountState.ACTIVE },
});

const assignment = (connectionState: TenantBillingAssignmentConnectionState) =>
  create(TenantBillingAssignmentSchema, {
    id: 'assignment-a',
    metadata: { name: 'assignment-a', tenant: tenant.id },
    spec: { billingAccount: { id: activeAccount.id } },
    status: { connectionState },
  });

const expectStatusLabel = (text: string) =>
  expect(screen.getByText(text).closest('.pf-v6-c-label')).toBeInTheDocument();

describe('TenantBillingStatus', () => {
  it('shows a tenant with no current assignment as plain not configured text', () => {
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({ accounts: [activeAccount] })}
      />,
    );

    expect(screen.getByText('Not configured')).toBeInTheDocument();
    expect(screen.getByText('Not configured').closest('.pf-v6-c-label')).toBeNull();
  });

  it('shows the linked account name as plain text when the assignment is connected', () => {
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({
          accounts: [activeAccount],
          assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
        })}
      />,
    );

    expect(screen.getByText('Harborline Capital')).toHaveClass('pf-v6-u-text-break-word');
    expect(screen.getByText('Harborline Capital').closest('.pf-v6-c-label')).toBeNull();
    expect(document.querySelector('svg')).toBeNull();
  });

  it('reports an inactive billing account', () => {
    const inactiveAccount = create(BillingAccountSchema, {
      id: activeAccount.id,
      status: { displayName: 'Harborline Capital', state: BillingAccountState.INACTIVE },
    });
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({
          accounts: [inactiveAccount],
          assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
        })}
      />,
    );

    expect(screen.getByText('Billing account inactive')).toBeInTheDocument();
    expectStatusLabel('Billing account inactive');
  });

  it('reports a pending assignment', () => {
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({
          accounts: [activeAccount],
          assignments: [assignment(TenantBillingAssignmentConnectionState.PENDING)],
        })}
      />,
    );

    expect(screen.getByText('Billing pending')).toBeInTheDocument();
    expectStatusLabel('Billing pending');
  });

  it('shows a loading note while the billing lists are being read', () => {
    renderWithProviders(
      <TenantBillingStatus tenant={tenant} billing={makeTenantBilling({ isLoading: true })} />,
    );

    expect(screen.getByText('Checking billing status…')).toBeInTheDocument();
  });

  it('shows a list read failure as returned instead of guessing the status', () => {
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({ listError: new Error('list failed') })}
      />,
    );

    expect(screen.getByText('list failed')).toBeInTheDocument();
  });
});
