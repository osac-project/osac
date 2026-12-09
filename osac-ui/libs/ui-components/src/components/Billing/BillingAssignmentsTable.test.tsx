import { create } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  type BillingAccount,
  BillingAccountSchema,
  BillingAccountState,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import BillingAssignmentsTable from './BillingAssignmentsTable';
import { renderWithProviders } from '../../test-utils/TestProviders';
import { tenantDetailsPath } from '../Tenant/routes';

const assignment = (id: string, tenant: string | undefined, accountId = 'acct-1') =>
  create(TenantBillingAssignmentSchema, {
    id,
    metadata: { name: `${id}-billing`, tenant },
    spec: { billingAccount: { id: accountId } },
  });

const linkedAccount = create(BillingAccountSchema, {
  id: 'acct-1',
  status: {
    displayName: 'Production account',
    state: BillingAccountState.ACTIVE,
    externalBillingAccountId: 'native-id-1',
  },
});

const renderTable = (
  assignments: ReturnType<typeof assignment>[],
  tenantNames = new Map<string, string>(),
  accountsById: ReadonlyMap<string, BillingAccount> = new Map([['acct-1', linkedAccount]]),
) =>
  renderWithProviders(
    <BillingAssignmentsTable
      assignments={assignments}
      accountsById={accountsById}
      tenantNames={tenantNames}
    />,
  );

describe('BillingAssignmentsTable', () => {
  it('uses the mock columns and shows linked account state words and external IDs', () => {
    const inactiveAccount = create(BillingAccountSchema, {
      id: 'acct-inactive',
      status: {
        displayName: 'Inactive account',
        state: BillingAccountState.INACTIVE,
      },
    });
    const unknownAccount = create(BillingAccountSchema, {
      id: 'acct-unknown',
      status: {
        displayName: 'Unknown account',
        state: BillingAccountState.UNKNOWN,
      },
    });
    renderTable(
      [
        assignment('a1', 'tenant-a'),
        assignment('a2', 'tenant-b', 'acct-inactive'),
        assignment('a3', 'tenant-c', 'acct-unknown'),
      ],
      new Map(),
      new Map([
        ['acct-1', linkedAccount],
        ['acct-inactive', inactiveAccount],
        ['acct-unknown', unknownAccount],
      ]),
    );

    const table = screen.getByRole('grid', { name: 'Linked OSAC tenants' });
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((header) => header.textContent),
    ).toEqual(['Linked tenant', 'Billing account', 'Status', 'External ID']);
    const rows = within(table).getAllByRole('row').slice(1);
    expect(
      within(rows[0])
        .getAllByRole('cell')
        .map((cell) => cell.textContent),
    ).toEqual(['tenant-a', 'Production account', 'Active', 'native-id-1']);
    expect(within(rows[1]).getByRole('cell', { name: 'Inactive' })).toBeInTheDocument();
    expect(within(rows[1]).getAllByRole('cell')[3]).toHaveTextContent('—');
    expect(within(rows[2]).getByRole('cell', { name: 'Unknown' })).toBeInTheDocument();
  });

  it('links the tenant name to its tenant details page', () => {
    renderTable([assignment('a1', 'tenant-a')], new Map([['tenant-a', 'Alpha tenant']]));

    expect(screen.getByRole('link', { name: 'Alpha tenant' })).toHaveAttribute(
      'href',
      tenantDetailsPath('tenant-a'),
    );
  });

  it('falls back to the tenant ID as the link text and encodes it in the href', () => {
    renderTable([assignment('a1', 'tenant a/1')]);

    const link = screen.getByRole('link', { name: 'tenant a/1' });
    expect(link).toHaveAttribute('href', '/admin/tenants/tenant%20a%2F1');
    expect(link).toHaveAttribute('href', tenantDetailsPath('tenant a/1'));
  });

  it('renders a dash and no tenant link when the assignment has no tenant', () => {
    renderTable([assignment('a1', undefined)]);

    const table = screen.getByRole('grid', { name: 'Linked OSAC tenants' });
    const [tenantCell] = within(within(table).getAllByRole('row')[1]).getAllByRole('cell');
    expect(tenantCell).toHaveTextContent('—');
    expect(within(table).queryByRole('link')).not.toBeInTheDocument();
  });

  it('shows a dash for the billing account when the account is not available', () => {
    renderTable(
      [assignment('a1', 'tenant-a'), assignment('a2', 'tenant-b', 'acct-gone')],
      new Map(),
      new Map([['acct-1', linkedAccount]]),
    );

    const table = screen.getByRole('grid', { name: 'Linked OSAC tenants' });
    const rows = within(table).getAllByRole('row').slice(1);
    expect(within(rows[0]).getAllByRole('cell')[1]).toHaveTextContent('Production account');
    expect(within(rows[1]).getAllByRole('cell')[1]).toHaveTextContent('—');
    expect(within(rows[1]).getAllByRole('cell')[2]).toHaveTextContent('Unknown');
  });

  it('uses the full ID for an active linked account without a label', () => {
    const unnamedAccount = create(BillingAccountSchema, {
      id: 'account-full-id',
      status: { state: BillingAccountState.ACTIVE },
    });

    renderTable(
      [assignment('a1', 'tenant-a', unnamedAccount.id)],
      new Map(),
      new Map([[unnamedAccount.id, unnamedAccount]]),
    );

    const table = screen.getByRole('grid', { name: 'Linked OSAC tenants' });
    expect(
      within(table).getByRole('cell', { name: 'Unnamed billing account (account-full-id)' }),
    ).toBeInTheDocument();
  });
});
