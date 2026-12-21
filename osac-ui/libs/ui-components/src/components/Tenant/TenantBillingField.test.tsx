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

import TenantBillingField from './TenantBillingField';
import { makeTenantBilling } from '../../test-utils/tenantBillingFixture';
import { renderWithProviders } from '../../test-utils/TestProviders';

const tenant = (externalBillingId?: string) =>
  create(TenantSchema, {
    id: 'tenant-a',
    metadata: { name: 'tenant-a' },
    spec: { externalBillingId },
  });

const account = create(BillingAccountSchema, {
  id: 'account-a',
  status: { displayName: 'Harborline Capital', state: BillingAccountState.ACTIVE },
});

const connectedAssignment = create(TenantBillingAssignmentSchema, {
  id: 'assignment-a',
  metadata: { name: 'assignment-a', tenant: 'tenant-a' },
  spec: { billingAccount: { id: account.id } },
  status: { connectionState: TenantBillingAssignmentConnectionState.CONNECTED },
});

describe('TenantBillingField', () => {
  it('keeps the free-text external billing ID editable when billing is not configured', () => {
    renderWithProviders(
      <TenantBillingField
        tenant={tenant('external-123')}
        billing={makeTenantBilling({ configured: false, providerName: 'billing provider' })}
      />,
    );

    expect(screen.getByText('external-123')).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: 'Edit external billing ID for tenant-a' }),
    ).toBeInTheDocument();
  });

  it('offers to add a free-text external billing ID when none is set', () => {
    renderWithProviders(
      <TenantBillingField
        tenant={tenant()}
        billing={makeTenantBilling({ configured: false, providerName: 'billing provider' })}
      />,
    );

    expect(
      screen.getByRole('button', { name: 'Add external billing ID for tenant-a' }),
    ).toBeInTheDocument();
  });

  it('shows both the billing status and the free-text ID for a tenant without an assignment', () => {
    renderWithProviders(
      <TenantBillingField tenant={tenant('external-123')} billing={makeTenantBilling()} />,
    );

    expect(screen.getByText('Billing not linked yet')).toBeInTheDocument();
    expect(screen.getByText('external-123')).toBeInTheDocument();
  });

  it('shows only the linked account status once the tenant has a current assignment', () => {
    renderWithProviders(
      <TenantBillingField
        tenant={tenant('external-123')}
        billing={makeTenantBilling({ accounts: [account], assignments: [connectedAssignment] })}
      />,
    );

    expect(screen.getByText('Linked M360 billing account: Harborline Capital')).toBeInTheDocument();
    expect(screen.queryByText('external-123')).not.toBeInTheDocument();
  });
});
