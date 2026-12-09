import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent, { type UserEvent } from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatusSchema,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantBillingAssignments,
} from '@osac/types/private';
import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '@osac/ui-components/test-utils/createMockConnectTransport';

import { BillingPage } from './BillingPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const EXTERNAL_ID = 'ext-id-7f3a9c21';
const RAW_PROVIDER_TEXT = 'raw provider body token-9d2e';
const PENDING_REASON = 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED';
const CONFLICT_COPY =
  'The External ID set in the billing provider differs from the one OSAC stored; neither side was changed. The value in the provider must equal the one shown for this account; OSAC offers no way to clear it.';
const observed = timestampFromDate(new Date('2026-11-01T10:00:00Z'));
const assignedFrom = timestampFromDate(new Date('2026-10-01T00:00:00Z'));
const assignedTo = timestampFromDate(new Date('2026-10-15T00:00:00Z'));

const providerStatus = (state: BillingProviderState, providerKey = 'm360') =>
  create(BillingProviderStatusSchema, {
    state,
    providerKey,
    message: RAW_PROVIDER_TEXT,
  });

const accounts = [
  create(BillingAccountSchema, {
    id: 'acct-active',
    status: {
      displayName: 'Development account',
      baseCurrency: 'USD',
      state: BillingAccountState.ACTIVE,
      stateObservationTimestamp: observed,
      externalBillingAccountId: EXTERNAL_ID,
    },
  }),
  create(BillingAccountSchema, {
    id: 'acct-linked',
    status: {
      displayName: 'Production account',
      baseCurrency: 'GBP',
      state: BillingAccountState.ACTIVE,
      stateObservationTimestamp: observed,
    },
  }),
  create(BillingAccountSchema, {
    id: 'acct-pending',
    status: {
      displayName: 'Pending account',
      baseCurrency: '',
      state: BillingAccountState.ACTIVE,
      stateObservationTimestamp: observed,
    },
  }),
  create(BillingAccountSchema, {
    id: 'acct-inactive',
    status: {
      displayName: 'Legacy account',
      baseCurrency: 'EUR',
      state: BillingAccountState.INACTIVE,
      stateObservationTimestamp: observed,
    },
  }),
  create(BillingAccountSchema, {
    id: 'acct-unknown',
    status: {
      displayName: 'Unclassified account',
      baseCurrency: 'EUR',
      state: BillingAccountState.UNKNOWN,
      stateObservationTimestamp: observed,
    },
  }),
];

const assignments = [
  create(TenantBillingAssignmentSchema, {
    id: 'assignment-1',
    metadata: { name: 'tenant-a-billing', tenant: 'tenant-a' },
    spec: { billingAccount: { id: 'acct-linked' } },
    status: {
      connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
      effectiveFromTimestamp: assignedFrom,
    },
  }),
  create(TenantBillingAssignmentSchema, {
    id: 'assignment-2',
    metadata: { name: 'tenant-b-billing', tenant: 'tenant-b' },
    spec: { billingAccount: { id: 'acct-pending' } },
    status: {
      connectionState: TenantBillingAssignmentConnectionState.PENDING,
      effectiveFromTimestamp: assignedFrom,
    },
  }),
  create(TenantBillingAssignmentSchema, {
    id: 'assignment-3',
    metadata: { name: 'tenant-c-billing', tenant: 'tenant-c' },
    spec: { billingAccount: { id: 'acct-inactive' } },
    status: {
      connectionState: TenantBillingAssignmentConnectionState.FAILED,
      effectiveFromTimestamp: assignedFrom,
      effectiveToTimestamp: assignedTo,
    },
  }),
];

const tenants = [
  { id: 'tenant-a', metadata: { name: 'Alpha tenant' } },
  { id: 'tenant-b', metadata: { name: 'Beta tenant' } },
];

const pendingAssignment = () =>
  create(TenantBillingAssignmentSchema, {
    status: {
      connectionState: TenantBillingAssignmentConnectionState.PENDING,
      effectiveFromTimestamp: assignedFrom,
      message: `${PENDING_REASON}: ${RAW_PROVIDER_TEXT} ${EXTERNAL_ID}`,
    },
    id: assignments[1].id,
    metadata: assignments[1].metadata,
    spec: assignments[1].spec,
  });

const accountWithExternalBillingAccountId = (account: (typeof accounts)[number]) =>
  create(BillingAccountSchema, {
    id: account.id,
    metadata: {
      name: account.metadata?.name,
      tenant: account.metadata?.tenant,
      version: account.metadata?.version,
    },
    status: {
      displayName: account.status?.displayName,
      baseCurrency: account.status?.baseCurrency,
      state: account.status?.state,
      stateObservationTimestamp: account.status?.stateObservationTimestamp,
      externalBillingAccountId: EXTERNAL_ID,
    },
  });

const encodeStringField = (fieldNumber: number, value: string): number[] => {
  const bytes = [...new TextEncoder().encode(value)];
  return [(fieldNumber << 3) | 2, bytes.length, ...bytes];
};

const billingError = (code: Code, reason?: string) => {
  const error = new ConnectError(RAW_PROVIDER_TEXT, code);
  if (reason) {
    const value = new Uint8Array(encodeStringField(1, reason));
    error.details = [{ type: 'google.rpc.ErrorInfo', value }] as unknown as typeof error.details;
  }
  return error;
};

const renderBillingPage = (
  overrides: MockTransportOverrides = {},
  session: { role?: 'admin' | 'tenant-admin' } = {},
) => {
  const calls = { status: 0, accounts: 0, assignments: 0, tenants: 0 };
  const transport = createMockConnectTransport(
    {},
    {
      onTenantList: (req) => {
        calls.tenants += 1;
        return (
          overrides.onTenantList?.(req) ?? {
            items: tenants,
            size: tenants.length,
            total: tenants.length,
          }
        );
      },
      onBillingProviderStatusGet: () => {
        calls.status += 1;
        return (
          overrides.onBillingProviderStatusGet?.() ?? {
            object: providerStatus(BillingProviderState.AVAILABLE),
          }
        );
      },
      onBillingAccountsList: (req) => {
        calls.accounts += 1;
        return overrides.onBillingAccountsList?.(req) ?? { items: accounts };
      },
      onTenantBillingAssignmentsList: (req) => {
        calls.assignments += 1;
        return overrides.onTenantBillingAssignmentsList?.(req) ?? { items: assignments };
      },
      onTenantBillingAssignmentUpdate: (req) =>
        overrides.onTenantBillingAssignmentUpdate?.(req) ?? { object: req.object },
    },
  );
  const rpcSpy = vi.spyOn(transport, 'unary');
  renderWithProviders(<BillingPage />, {
    transport,
    session,
  });
  return Object.assign(calls, { rpcSpy });
};

const expectNoBillingData = () => {
  expect(document.body.textContent).not.toMatch(
    /invoice|rated transaction|draft charge|current balance/i,
  );
};

const countExternalId = (text: string | null | undefined) =>
  (text ?? '').split(EXTERNAL_ID).length - 1;

const expectExternalIdOnlyIn = (...scopes: HTMLElement[]) => {
  expect(countExternalId(document.body.textContent)).toBe(
    scopes.reduce((count, scope) => count + countExternalId(scope.textContent), 0),
  );
};

const accountsTable = () => screen.getByRole('grid', { name: 'Billing accounts', hidden: true });
const linkedTenantsTable = () => screen.getByRole('grid', { name: 'Linked OSAC tenants' });

const expandAccountsSection = async (user: UserEvent) => {
  await user.click(await screen.findByRole('button', { name: /^Billing accounts/ }));
};

const expandAccountsTable = async (user: UserEvent) => {
  await expandAccountsSection(user);
  return screen.findByRole('grid', { name: 'Billing accounts' });
};

const remediationPanel = () =>
  screen.getByRole('region', { name: 'Billing assignment remediation' });

describe('BillingPage', () => {
  it('renders the provider intro, the balance notice, and summary counts when billing is available', async () => {
    renderBillingPage();

    expect(await screen.findByRole('heading', { name: 'Billing', level: 1 })).toBeInTheDocument();
    expect(
      await screen.findByText(
        'Account status comes from M360. Linked tenants are M360 accounts with an External ID set for OSAC.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByText('Account balances are not shown in OSAC')).toBeInTheDocument();
    expect(
      screen.getByText('OSAC uses M360 for account status and tenant linking only.'),
    ).toBeInTheDocument();

    const activeCard = screen.getByRole('article', { name: 'Active M360 accounts' });
    expect(within(activeCard).getByText('3')).toBeInTheDocument();
    expect(within(activeCard).getByText('Accounts with Active status in M360')).toBeInTheDocument();
    const linkedCard = screen.getByRole('article', { name: 'Linked OSAC tenants' });
    expect(within(linkedCard).getByText('2')).toBeInTheDocument();
    expect(
      within(linkedCard).getByText('OSAC tenants linked to M360 accounts'),
    ).toBeInTheDocument();
  });

  it('shows a decorative icon before the name of each summary card', async () => {
    renderBillingPage();

    for (const name of ['Active M360 accounts', 'Linked OSAC tenants']) {
      const card = await screen.findByRole('article', { name });
      const icon = card.querySelector('svg');
      expect(icon).toHaveAttribute('aria-hidden', 'true');
      expect(icon?.compareDocumentPosition(within(card).getByText(name))).toBe(
        Node.DOCUMENT_POSITION_FOLLOWING,
      );
    }
  });

  it('places the two summary cards side by side at half width from medium screens up', async () => {
    renderBillingPage();

    const activeItem = (
      await screen.findByRole('article', { name: 'Active M360 accounts' })
    ).closest('.pf-v6-l-grid__item');
    const linkedItem = screen
      .getByRole('article', { name: 'Linked OSAC tenants' })
      .closest('.pf-v6-l-grid__item');
    expect(activeItem).toHaveClass('pf-m-6-col-on-md');
    expect(linkedItem).toHaveClass('pf-m-6-col-on-md');
    expect(activeItem?.parentElement).toHaveClass('pf-v6-l-grid');
    expect(activeItem?.parentElement).toBe(linkedItem?.parentElement);
  });

  it('collapses the billing accounts section by default and expands it on click', async () => {
    const user = userEvent.setup();
    const calls = renderBillingPage();

    const toggle = await screen.findByRole('button', { name: 'Billing accounts (5)' });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(accountsTable()).not.toBeVisible();
    expect(calls.accounts).toBe(1);

    await user.click(toggle);

    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(await screen.findByRole('grid', { name: 'Billing accounts' })).toBeVisible();
    expect(calls.accounts).toBe(1);
  });

  it('lists accounts with plain state labels', async () => {
    const user = userEvent.setup();
    renderBillingPage();

    const table = await expandAccountsTable(user);
    expect(within(table).getByRole('cell', { name: 'Development account' })).toBeInTheDocument();
    expect(within(table).getAllByRole('cell', { name: 'Active' })).toHaveLength(3);
    expect(within(table).getByRole('cell', { name: 'Inactive' })).toBeInTheDocument();
    expect(within(table).getByRole('cell', { name: 'Unknown' })).toBeInTheDocument();
    expect(
      within(table).queryByText(/Already linked|account inactive|state unknown/),
    ).not.toBeInTheDocument();
    expect(within(table).getAllByRole('row')).toHaveLength(6);
    within(table)
      .getAllByText('Active')
      .forEach((label) => expect(label.closest('.pf-v6-c-label')).toHaveClass('pf-m-green'));
    expect(within(table).getByText('Inactive').closest('.pf-v6-c-label')).toHaveClass('pf-m-red');
    expect(within(table).getByText('Unknown').closest('.pf-v6-c-label')).not.toHaveClass(
      'pf-m-green',
      'pf-m-red',
    );
  });

  it('shows an explicit not-provided label when the base currency is empty', async () => {
    const user = userEvent.setup();
    renderBillingPage();

    const table = await expandAccountsTable(user);
    expect(within(table).getByRole('cell', { name: 'Not provided' })).toBeInTheDocument();
    expect(within(table).getByRole('cell', { name: 'USD' })).toBeInTheDocument();
  });

  it('shows the external billing account ID in the accounts table, or a dash when none is stored', async () => {
    const user = userEvent.setup();
    renderBillingPage();

    const table = await expandAccountsTable(user);
    expect(within(table).getByRole('columnheader', { name: 'External ID' })).toBeInTheDocument();
    expect(within(table).getByRole('cell', { name: EXTERNAL_ID })).toBeInTheDocument();
    const rows = within(table).getAllByRole('row').slice(1);
    expect(rows.map((row) => within(row).getAllByRole('cell')[1].textContent)).toEqual([
      EXTERNAL_ID,
      '—',
      '—',
      '—',
      '—',
    ]);
  });

  it('shows the linked accounts in the linked-tenants table', async () => {
    const user = userEvent.setup();
    renderBillingPage();

    const table = await expandAccountsTable(user);
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((header) => header.textContent),
    ).toEqual(['Billing account', 'External ID', 'Status', 'Base currency']);

    const linkedTenants = await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    expect(
      within(linkedTenants)
        .getAllByRole('columnheader')
        .map((header) => header.textContent),
    ).toEqual(['Linked tenant', 'Billing account', 'Status', 'External ID']);
    const linkedRows = within(linkedTenants).getAllByRole('row').slice(1);
    expect(within(linkedRows[0]).getAllByRole('cell')[1]).toHaveTextContent('Production account');
    expect(within(linkedRows[1]).getAllByRole('cell')[1]).toHaveTextContent('Pending account');
  });

  it('keeps active accounts without a display name in the table and counts', async () => {
    const user = userEvent.setup();
    renderBillingPage({
      onBillingAccountsList: () => ({
        items: [
          ...accounts,
          create(BillingAccountSchema, {
            id: 'acct-unnamed-with-full-id',
            status: {
              baseCurrency: 'USD',
              state: BillingAccountState.ACTIVE,
            },
          }),
          create(BillingAccountSchema, {
            id: 'acct-inactive-blank',
            status: {
              displayName: '   ',
              state: BillingAccountState.INACTIVE,
            },
          }),
        ],
      }),
    });

    const table = await expandAccountsTable(user);
    expect(within(table).getAllByRole('row')).toHaveLength(7);
    expect(
      within(table).getByRole('cell', {
        name: 'Unnamed billing account (acct-unnamed-with-full-id)',
      }),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Billing accounts (6)' })).toBeInTheDocument();
    const activeCard = screen.getByRole('article', { name: 'Active M360 accounts' });
    expect(within(activeCard).getByText('4')).toBeInTheDocument();
    expectExternalIdOnlyIn(accountsTable());
  });

  it('shows the fallback label for a linked active account without a display name', async () => {
    renderBillingPage({
      onBillingAccountsList: () => ({
        items: accounts.map((account) =>
          account.id === 'acct-linked'
            ? create(BillingAccountSchema, {
                id: account.id,
                status: { state: account.status?.state },
              })
            : account,
        ),
      }),
    });

    const table = await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    const cells = within(within(table).getAllByRole('row')[1]).getAllByRole('cell');
    expect(cells[1]).toHaveTextContent('Unnamed billing account (acct-linked)');
    expect(cells[2]).toHaveTextContent('Active');
    expect(cells[3]).toHaveTextContent('—');
  });

  it('shows a dash instead of crashing when an assignment points to a filtered account', async () => {
    renderBillingPage({
      onBillingAccountsList: () => ({
        items: accounts.filter((account) => account.id !== 'acct-linked'),
      }),
    });

    const table = await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    const cells = within(within(table).getAllByRole('row')[1]).getAllByRole('cell');
    expect(cells[1]).toHaveTextContent('—');
    expect(cells[2]).toHaveTextContent('Unknown');
    expect(within(table).getByRole('cell', { name: 'Unknown' })).toBeInTheDocument();
  });

  it('shows only current linked assignments with account state words', async () => {
    renderBillingPage();

    const table = await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    const rows = within(table).getAllByRole('row');
    expect(rows).toHaveLength(3);
    expect(within(rows[1]).getByRole('cell', { name: 'Alpha tenant' })).toBeInTheDocument();
    expect(within(rows[1]).getByRole('cell', { name: 'Production account' })).toBeInTheDocument();
    expect(within(rows[1]).getByRole('cell', { name: 'Active' })).toBeInTheDocument();
    expect(within(rows[2]).getByRole('cell', { name: 'Active' })).toBeInTheDocument();
    expect(within(table).queryByRole('cell', { name: 'tenant-c' })).not.toBeInTheDocument();
    expect(
      within(table).queryByRole('columnheader', { name: 'Assignment state' }),
    ).not.toBeInTheDocument();
    expect(
      within(table).queryByRole('columnheader', { name: 'Effective from' }),
    ).not.toBeInTheDocument();
    expect(
      within(table).queryByRole('columnheader', { name: 'Effective to' }),
    ).not.toBeInTheDocument();
    expect(within(table).queryByRole('columnheader', { name: 'Actions' })).not.toBeInTheDocument();
    expect(within(table).queryByRole('columnheader', { name: 'Approval' })).not.toBeInTheDocument();
  });

  it('refreshes accounts and linked tenants when Refresh is pressed', async () => {
    const calls = renderBillingPage();
    const user = userEvent.setup();
    await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    expect(calls.accounts).toBe(1);
    expect(calls.assignments).toBe(1);

    await user.click(screen.getByRole('button', { name: 'Refresh' }));

    await waitFor(() => {
      expect(calls.accounts).toBe(2);
      expect(calls.assignments).toBe(2);
    });
  });

  it('places Refresh below the Linked OSAC tenants heading with no page-level assignment action', async () => {
    renderBillingPage();

    const heading = await screen.findByRole('heading', { name: 'Linked OSAC tenants', level: 2 });
    const refresh = screen.getByRole('button', { name: 'Refresh' });
    expect(heading.compareDocumentPosition(refresh)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(screen.queryByRole('button', { name: 'Assign tenant' })).not.toBeInTheDocument();
    const table = await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    expect(refresh.compareDocumentPosition(table)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });

  it('shows a loading state while the provider status is pending', () => {
    renderBillingPage({ onBillingProviderStatusGet: () => new Promise(() => {}) });

    expect(screen.getByRole('progressbar')).toBeInTheDocument();
  });

  it('explains that billing is off and sends no account or assignment requests', async () => {
    const calls = renderBillingPage({
      onBillingProviderStatusGet: () => ({
        object: providerStatus(BillingProviderState.NOT_CONFIGURED, ''),
      }),
    });

    expect(
      await screen.findByRole('heading', { name: 'Billing is not configured' }),
    ).toBeInTheDocument();
    expect(screen.queryByRole('grid')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Refresh' })).not.toBeInTheDocument();
    expect(calls.status).toBe(1);
    expect(calls.accounts).toBe(0);
    expect(calls.assignments).toBe(0);
    expect(calls.tenants).toBe(0);
  });

  it('shows a provider warning without the raw provider message when the provider is unavailable', async () => {
    renderBillingPage({
      onBillingProviderStatusGet: () => ({
        object: providerStatus(BillingProviderState.UNAVAILABLE),
      }),
    });

    expect(await screen.findByText('Billing provider unavailable')).toBeInTheDocument();
    expect(screen.queryByText(RAW_PROVIDER_TEXT)).not.toBeInTheDocument();
  });

  it('shows an empty state when no accounts are discovered', async () => {
    const user = userEvent.setup();
    renderBillingPage({ onBillingAccountsList: () => ({ items: [] }) });

    await expandAccountsSection(user);
    expect(await screen.findByText('No billing accounts found')).toBeInTheDocument();
  });

  it('explains an account list failure with only its allowlisted reason code', async () => {
    const user = userEvent.setup();
    renderBillingPage({
      onBillingAccountsList: () => {
        throw billingError(Code.Unavailable, 'BILLING_PROVIDER_UNAVAILABLE');
      },
    });

    await expandAccountsSection(user);
    expect(
      await screen.findByRole('heading', { name: 'Could not load billing accounts' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('The billing provider is unavailable. Try again later.'),
    ).toBeInTheDocument();
    expect(screen.getByText('Reason code: BILLING_PROVIDER_UNAVAILABLE')).toBeInTheDocument();
    expect(screen.queryByText(RAW_PROVIDER_TEXT)).not.toBeInTheDocument();
  });

  it('uses a generic explanation and no code for unlisted failures', async () => {
    const user = userEvent.setup();
    renderBillingPage({
      onBillingAccountsList: () => {
        throw new ConnectError(RAW_PROVIDER_TEXT, Code.Internal);
      },
    });

    await expandAccountsSection(user);
    expect(
      await screen.findByText('Billing data could not be loaded. Try again later.'),
    ).toBeInTheDocument();
    expect(screen.queryByText(/Reason code/)).not.toBeInTheDocument();
    expect(screen.queryByText(RAW_PROVIDER_TEXT)).not.toBeInTheDocument();
  });

  it('shows a safe status error when the provider status cannot be read', async () => {
    renderBillingPage({
      onBillingProviderStatusGet: () => {
        throw new ConnectError(RAW_PROVIDER_TEXT, Code.Internal);
      },
    });

    expect(
      await screen.findByRole('heading', { name: 'Could not check billing status' }),
    ).toBeInTheDocument();
    expect(screen.queryByText(RAW_PROVIDER_TEXT)).not.toBeInTheDocument();
  });

  it('shows the unauthorized state when the server denies billing access', async () => {
    renderBillingPage({
      onBillingProviderStatusGet: () => {
        throw billingError(Code.PermissionDenied);
      },
    });

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(screen.queryByText(RAW_PROVIDER_TEXT)).not.toBeInTheDocument();
  });

  it('shows the unauthorized state without billing requests for non-admin sessions', async () => {
    const calls = renderBillingPage({}, { role: 'tenant-admin' });

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(calls.status).toBe(0);
    expect(calls.accounts).toBe(0);
    expect(calls.assignments).toBe(0);
  });

  it('never renders the external billing account id, balances, or invoice data in errors', async () => {
    const user = userEvent.setup();
    renderBillingPage({
      onBillingAccountsList: () => {
        throw new ConnectError(`provider error ${EXTERNAL_ID}`, Code.Internal);
      },
    });

    await expandAccountsSection(user);
    await screen.findByRole('heading', { name: 'Could not load billing accounts' });
    expect(document.body.textContent).not.toContain(EXTERNAL_ID);
    expectNoBillingData();
  });

  it('never renders the external billing account id or billing data in the page', async () => {
    const user = userEvent.setup();
    renderBillingPage();

    await expandAccountsTable(user);
    expectExternalIdOnlyIn(accountsTable());
    expectNoBillingData();
  });

  it('links current tenant names to details and omits historical assignments and actions', async () => {
    renderBillingPage();

    const table = await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    const rows = within(table).getAllByRole('row');
    expect(rows).toHaveLength(3);
    expect(within(rows[1]).getByRole('link', { name: 'Alpha tenant' })).toHaveAttribute(
      'href',
      '/admin/tenants/tenant-a',
    );
    expect(within(rows[2]).getByRole('link', { name: 'Beta tenant' })).toHaveAttribute(
      'href',
      '/admin/tenants/tenant-b',
    );
    expect(within(table).queryByRole('link', { name: 'tenant-c' })).not.toBeInTheDocument();
    expect(within(table).queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
  });

  it('shows the name of a linked tenant on the second page', async () => {
    const tenantOffsets: number[] = [];
    const firstPageTenants = Array.from({ length: 100 }, (_, index) => ({
      id: `tenant-${index}`,
      metadata: { name: `Tenant ${index}` },
    }));
    renderBillingPage({
      onTenantList: (request) => {
        const offset = request.offset ?? 0;
        tenantOffsets.push(offset);
        const items =
          offset === 0
            ? firstPageTenants
            : [
                {
                  id: 'tenant-past-100',
                  metadata: { name: 'Tenant past 100' },
                },
              ];
        return { items, size: items.length, total: 101 };
      },
      onTenantBillingAssignmentsList: () => ({
        items: [
          create(TenantBillingAssignmentSchema, {
            id: 'assignment-past-100',
            metadata: { name: 'tenant-past-100-billing', tenant: 'tenant-past-100' },
            spec: { billingAccount: { id: 'acct-linked' } },
            status: {
              connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
              effectiveFromTimestamp: assignedFrom,
            },
          }),
        ],
      }),
    });

    const table = await screen.findByRole('grid', { name: 'Linked OSAC tenants' });
    const linkedTenant = await within(table).findByRole('link', { name: 'Tenant past 100' });
    expect(linkedTenant).toHaveAttribute('href', '/admin/tenants/tenant-past-100');
    expect(within(table).queryByRole('link', { name: 'tenant-past-100' })).not.toBeInTheDocument();
    expect(tenantOffsets).toEqual([0, 100]);
  });

  it('shows only the PENDING reason prefix and its remediation ID, then re-submits the same assignment', async () => {
    const user = userEvent.setup();
    const pending = pendingAssignment();
    const pendingAccount = accountWithExternalBillingAccountId(accounts[2]);
    let currentAssignments = [assignments[0], pending, assignments[2]];
    let updateRequest:
      | Parameters<NonNullable<MockTransportOverrides['onTenantBillingAssignmentUpdate']>>[0]
      | undefined;
    renderBillingPage({
      onBillingAccountsList: () => ({
        items: [accounts[0], accounts[1], pendingAccount, ...accounts.slice(3)],
      }),
      onTenantBillingAssignmentsList: () => ({ items: currentAssignments }),
      onTenantBillingAssignmentUpdate: (request) => {
        updateRequest = request;
        const connected = create(TenantBillingAssignmentSchema, {
          id: pending.id,
          metadata: pending.metadata,
          spec: pending.spec,
          status: {
            connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
            effectiveFromTimestamp: pending.status?.effectiveFromTimestamp,
            message: '',
          },
        });
        currentAssignments = [assignments[0], connected, assignments[2]];
        return { object: connected };
      },
    });

    expect(await screen.findByText(`Reason code: ${PENDING_REASON}`)).toBeInTheDocument();
    expect(
      screen.getByText(
        "Set the account's native external ID field in the billing provider to the value shown below, then re-submit the assignment to re-verify.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText('External billing account ID')).toBeInTheDocument();
    expectExternalIdOnlyIn(accountsTable(), linkedTenantsTable(), remediationPanel());
    expect(
      within(linkedTenantsTable()).getByRole('cell', { name: EXTERNAL_ID }),
    ).toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RAW_PROVIDER_TEXT);
    expect(document.body.textContent).not.toMatch(/provider was updated|provider updated/i);

    await user.click(screen.getByRole('button', { name: 'Re-submit assignment' }));

    expect(updateRequest).toBeDefined();
    expect(
      await screen.findByText('Assignment re-submitted: Billing connected'),
    ).toBeInTheDocument();
    expect(updateRequest?.object?.id).toBe('assignment-2');
    expect(updateRequest?.object?.metadata?.name).toBe('tenant-b-billing');
    expect(updateRequest?.object?.metadata?.tenant).toBe('tenant-b');
    expect(updateRequest?.object?.spec?.billingAccount?.id).toBe('acct-pending');
    expect(updateRequest?.updateMask?.paths).toEqual(['spec.billing_account']);
    await waitFor(() => expectExternalIdOnlyIn(accountsTable(), linkedTenantsTable()));
  });

  it('shows a safe conflict when re-submission detects a provider value mismatch', async () => {
    const user = userEvent.setup();
    const pending = pendingAssignment();
    const pendingAccount = accountWithExternalBillingAccountId(accounts[2]);
    renderBillingPage({
      onBillingAccountsList: () => ({
        items: [accounts[0], accounts[1], pendingAccount, ...accounts.slice(3)],
      }),
      onTenantBillingAssignmentsList: () => ({ items: [assignments[0], pending, assignments[2]] }),
      onTenantBillingAssignmentUpdate: () => {
        throw billingError(Code.FailedPrecondition, 'BILLING_CORRELATION_ID_CONFLICT');
      },
    });

    await screen.findByRole('region', { name: 'Billing assignment remediation' });
    await user.click(screen.getByRole('button', { name: 'Re-submit assignment' }));

    expect(
      await screen.findByText('Reason code: BILLING_CORRELATION_ID_CONFLICT'),
    ).toBeInTheDocument();
    const errorText = screen.getByText(CONFLICT_COPY);
    expect(errorText).toBeInTheDocument();
    expect(errorText.closest('[data-ouia-component-type="PF6/Alert"]')?.textContent).not.toContain(
      EXTERNAL_ID,
    );
    expectExternalIdOnlyIn(accountsTable(), linkedTenantsTable(), remediationPanel());
    expect(document.body.textContent).not.toContain(RAW_PROVIDER_TEXT);
  });

  it('shows only safe copy for a failed re-submit and refreshes the billing lists', async () => {
    const user = userEvent.setup();
    const pending = pendingAssignment();
    const pendingAccount = accountWithExternalBillingAccountId(accounts[2]);
    let accountLists = 0;
    let assignmentLists = 0;
    renderBillingPage({
      onBillingAccountsList: () => {
        accountLists += 1;
        return { items: [accounts[0], accounts[1], pendingAccount, ...accounts.slice(3)] };
      },
      onTenantBillingAssignmentsList: () => {
        assignmentLists += 1;
        return { items: [assignments[0], pending] };
      },
      onTenantBillingAssignmentUpdate: () => {
        throw new ConnectError(RAW_PROVIDER_TEXT, Code.Unavailable);
      },
    });

    await screen.findByRole('region', { name: 'Billing assignment remediation' });
    await user.click(screen.getByRole('button', { name: 'Re-submit assignment' }));

    const safeError = await screen.findByText(
      'The billing provider is unavailable. Try again later.',
    );
    expect(safeError.closest('[data-ouia-component-type="PF6/Alert"]')?.textContent).not.toContain(
      EXTERNAL_ID,
    );
    expect(document.body.textContent).not.toContain(RAW_PROVIDER_TEXT);
    expectExternalIdOnlyIn(accountsTable(), linkedTenantsTable(), remediationPanel());
    expect(accountLists).toBeGreaterThan(1);
    expect(assignmentLists).toBeGreaterThan(1);
  });

  it('never sends BillingAccounts or TenantBillingAssignments Get/Delete RPCs', async () => {
    const calls = renderBillingPage();
    await screen.findByRole('grid', { name: 'Linked OSAC tenants' });

    const forbiddenCalls = calls.rpcSpy.mock.calls
      .map(([method]) => `${method.parent.typeName}.${method.name.toLowerCase()}`)
      .filter((method) =>
        [BillingAccounts.typeName, TenantBillingAssignments.typeName].some(
          (service) => method === `${service}.get` || method === `${service}.delete`,
        ),
      );
    expect(forbiddenCalls).toEqual([]);
  });
});
