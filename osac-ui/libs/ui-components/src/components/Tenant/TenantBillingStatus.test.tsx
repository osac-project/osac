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

describe('TenantBillingStatus', () => {
  it('reports a tenant with no current assignment as not linked yet', () => {
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({ accounts: [activeAccount] })}
      />,
    );

    expect(screen.getByText('Billing not linked yet')).toBeInTheDocument();
  });

  it('names the linked provider account when the assignment is connected', () => {
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({
          accounts: [activeAccount],
          assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
        })}
      />,
    );

    expect(screen.getByText('Linked M360 billing account: Harborline Capital')).toBeInTheDocument();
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
  });

  it('shows a loading note while the billing lists are being read', () => {
    renderWithProviders(
      <TenantBillingStatus tenant={tenant} billing={makeTenantBilling({ isLoading: true })} />,
    );

    expect(screen.getByText('Checking billing status…')).toBeInTheDocument();
  });

  it('explains a list read failure instead of guessing the status', () => {
    renderWithProviders(
      <TenantBillingStatus
        tenant={tenant}
        billing={makeTenantBilling({ listError: new Error('list failed') })}
      />,
    );

    expect(
      screen.getByText('Billing data could not be loaded. Try again later.'),
    ).toBeInTheDocument();
  });
});
