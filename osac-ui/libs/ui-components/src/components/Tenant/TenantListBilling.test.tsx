import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatusSchema,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantBillingAssignments,
  TenantSchema,
  TenantState,
} from '@osac/types/private';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';
import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '@osac/ui-components/test-utils/createMockConnectTransport';

import TenantListPage from './TenantListPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const EXTERNAL_ID = 'ext-id-list-7f3a9c21';
const LEGACY_ID = 'LEGACY-ID-123';
const UNLINKED_ID = 'UNLINKED-ID-789';
const CONNECTED_ACCOUNT_NAME = 'Production account';

vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) =>
  window.setTimeout(() => callback(0), 0),
);

const accounts = [
  create(BillingAccountSchema, {
    id: 'acct-prod',
    status: {
      displayName: 'Production account',
      baseCurrency: 'USD',
      state: BillingAccountState.ACTIVE,
      externalBillingAccountId: EXTERNAL_ID,
    },
  }),
  create(BillingAccountSchema, {
    id: 'acct-legacy',
    status: {
      displayName: 'Legacy account',
      baseCurrency: 'EUR',
      state: BillingAccountState.INACTIVE,
    },
  }),
];

const assignment = (
  id: string,
  tenant: string,
  accountId: string,
  connectionState: TenantBillingAssignmentConnectionState,
) =>
  create(TenantBillingAssignmentSchema, {
    id,
    metadata: { name: `billing-${tenant}`, tenant },
    spec: { billingAccount: { id: accountId } },
    status: { connectionState },
  });

const tenantFixtures = [
  create(TenantSchema, {
    id: 'tenant-connected',
    metadata: { name: 'connected-tenant' },
    spec: { domains: ['connected.example.com'], externalBillingId: LEGACY_ID },
  }),
  create(TenantSchema, {
    id: 'tenant-pending',
    metadata: { name: 'pending-tenant' },
    spec: { domains: ['pending.example.com'] },
  }),
  create(TenantSchema, {
    id: 'tenant-none',
    metadata: { name: 'unlinked-tenant' },
    spec: { domains: ['unlinked.example.com'], externalBillingId: UNLINKED_ID },
  }),
  create(TenantSchema, {
    id: 'tenant-failed',
    metadata: { name: 'failed-tenant' },
    spec: { domains: ['failed.example.com'] },
  }),
  create(TenantSchema, {
    id: 'tenant-inactive',
    metadata: { name: 'inactive-tenant' },
    spec: { domains: ['inactive.example.com'] },
  }),
];

const assignmentFixtures = [
  assignment(
    'a-connected',
    'tenant-connected',
    'acct-prod',
    TenantBillingAssignmentConnectionState.CONNECTED,
  ),
  assignment(
    'a-pending',
    'tenant-pending',
    'acct-prod',
    TenantBillingAssignmentConnectionState.PENDING,
  ),
  assignment(
    'a-failed',
    'tenant-failed',
    'acct-prod',
    TenantBillingAssignmentConnectionState.FAILED,
  ),
  assignment(
    'a-inactive',
    'tenant-inactive',
    'acct-legacy',
    TenantBillingAssignmentConnectionState.CONNECTED,
  ),
];

const providerStatus = (state: BillingProviderState) =>
  create(BillingProviderStatusSchema, { state, providerKey: 'm360' });

const renderTenantList = (
  status: BillingProviderState = BillingProviderState.AVAILABLE,
  accountsOverride?: MockTransportOverrides['onBillingAccountsList'],
) => {
  const calls = { accounts: 0, assignments: 0 };
  const assignmentFilters: Array<string | undefined> = [];
  const tenantListFilters: Array<string | undefined> = [];
  const transport = createMockConnectTransport(
    { tenants: tenantFixtures },
    {
      onTenantList: (req) => {
        tenantListFilters.push(req.filter);
        return { items: tenantFixtures };
      },
      onBillingProviderStatusGet: () => ({ object: providerStatus(status) }),
      onBillingAccountsList: (req) => {
        calls.accounts += 1;
        return accountsOverride?.(req) ?? { items: accounts };
      },
      onTenantBillingAssignmentsList: (req) => {
        calls.assignments += 1;
        assignmentFilters.push(req.filter);
        return { items: assignmentFixtures };
      },
    },
  );
  const rpcSpy = vi.spyOn(transport, 'unary');
  const rendered = renderWithProviders(<TenantListPage />, { transport });
  return { calls, assignmentFilters, rpcSpy, tenantListFilters, user: rendered.user };
};

const billingRpcMethods = (
  rpcSpy: ReturnType<typeof renderTenantList>['rpcSpy'],
  services: Array<{ typeName: string }>,
) =>
  rpcSpy.mock.calls
    .map(([method]) => `${method.parent.typeName}.${method.name.toLowerCase()}`)
    .filter((method) => services.some((service) => method.startsWith(`${service.typeName}.`)));

const rowFor = (name: string) => screen.getByRole('row', { name: new RegExp(name) });

const billingCellFor = (name: string) =>
  rowFor(name).querySelector<HTMLElement>('td[data-label="Billing account"]');

const SETUP_HREF = (tenantId: string) => `/admin/tenants/${tenantId}/edit?step=billing`;

describe('TenantListPage with billing off', () => {
  beforeEach(() => {
    localStorage.clear();
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
  });

  it('keeps the free-text external billing ID and sends no billing account or assignment requests', async () => {
    const { calls, rpcSpy } = renderTenantList(BillingProviderState.NOT_CONFIGURED);

    expect(await screen.findByText(LEGACY_ID)).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'External billing ID' })).toBeInTheDocument();
    expect(screen.queryByRole('columnheader', { name: 'Billing account' })).not.toBeInTheDocument();
    expect(document.querySelector('.pf-m-warning')).toBeNull();
    expect(
      screen.getByRole('button', { name: 'Edit external billing ID for unlinked-tenant' }),
    ).toBeInTheDocument();
    expect(calls).toEqual({ accounts: 0, assignments: 0 });
    expect(billingRpcMethods(rpcSpy, [BillingAccounts, TenantBillingAssignments])).toEqual([]);
  });

  it('sends the pending lifecycle filter in the Tenants.List request', async () => {
    const { tenantListFilters, user } = renderTenantList(BillingProviderState.NOT_CONFIGURED);

    expect(await screen.findByText('connected-tenant')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'State' }));
    await user.click(screen.getByRole('checkbox', { name: 'Pending' }));

    await waitFor(() => {
      expect(tenantListFilters.at(-1)).toBe(
        `this.metadata.deletion_timestamp == null && this.status.state in [${TenantState.PENDING}]`,
      );
    });
  });

  it('keeps the free-text view and sends no billing list requests when provider status is denied', async () => {
    const accountCalls = { count: 0 };
    const transport = createMockConnectTransport(
      { tenants: tenantFixtures },
      {
        onBillingProviderStatusGet: () => {
          throw new ConnectError('denied', Code.PermissionDenied);
        },
        onBillingAccountsList: () => {
          accountCalls.count += 1;
          return { items: accounts };
        },
      },
    );
    renderWithProviders(<TenantListPage />, { transport });

    expect(await screen.findByText(LEGACY_ID)).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'External billing ID' })).toBeInTheDocument();
    expect(accountCalls.count).toBe(0);
  });
});

describe('TenantListPage with billing configured', () => {
  beforeEach(() => {
    localStorage.clear();
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
  });

  it('shows each tenant billing state as text with one assignment and one account request', async () => {
    const { calls, assignmentFilters, rpcSpy } = renderTenantList();

    expect(await screen.findByText(CONNECTED_ACCOUNT_NAME)).toBeInTheDocument();
    expect(
      within(rowFor('connected-tenant')).getByText(CONNECTED_ACCOUNT_NAME),
    ).toBeInTheDocument();
    expect(billingCellFor('pending-tenant')).toHaveTextContent('Billing pending');
    expect(within(rowFor('unlinked-tenant')).getByText('Not configured')).toBeInTheDocument();
    expect(
      within(rowFor('failed-tenant')).getByText('Billing account not linked'),
    ).toBeInTheDocument();
    expect(
      within(rowFor('inactive-tenant')).getByText('Billing account inactive'),
    ).toBeInTheDocument();

    expect(screen.getByRole('columnheader', { name: 'Billing account' })).toBeInTheDocument();
    expect(
      screen.queryByRole('columnheader', { name: 'External billing ID' }),
    ).not.toBeInTheDocument();
    expect(calls).toEqual({ accounts: 1, assignments: 1 });
    expect(assignmentFilters).toEqual([
      'this.metadata.tenant in ["tenant-connected", "tenant-pending", "tenant-none", "tenant-failed", "tenant-inactive"]',
    ]);
    expect(
      billingRpcMethods(rpcSpy, [BillingAccounts, TenantBillingAssignments]).filter(
        (method) => method.endsWith('.get') || method.endsWith('.delete'),
      ),
    ).toEqual([]);
  });

  it('shows a checking state instead of not configured while page assignments load', async () => {
    let releaseAssignments: () => void = () => {};
    const assignmentsGate = new Promise<void>((resolve) => {
      releaseAssignments = resolve;
    });
    const transport = createMockConnectTransport(
      { tenants: tenantFixtures },
      {
        onTenantList: () => ({ items: tenantFixtures }),
        onBillingProviderStatusGet: () => ({
          object: providerStatus(BillingProviderState.AVAILABLE),
        }),
        onBillingAccountsList: () => ({ items: accounts }),
        onTenantBillingAssignmentsList: async () => {
          await assignmentsGate;
          return { items: assignmentFixtures };
        },
      },
    );
    renderWithProviders(<TenantListPage />, { transport });

    await waitFor(() => {
      expect(billingCellFor('pending-tenant')).toHaveTextContent('Checking billing status…');
    });
    expect(screen.queryByText('Not configured')).not.toBeInTheDocument();

    releaseAssignments();

    expect(await screen.findByText(CONNECTED_ACCOUNT_NAME)).toBeInTheDocument();
    expect(screen.getByText('Not configured')).toBeInTheDocument();
  });

  it('reads unscoped current assignments only for billing-dependent setup filters', async () => {
    const { assignmentFilters, tenantListFilters, user } = renderTenantList();

    expect(await screen.findByText(CONNECTED_ACCOUNT_NAME)).toBeInTheDocument();
    expect(assignmentFilters).toEqual([
      'this.metadata.tenant in ["tenant-connected", "tenant-pending", "tenant-none", "tenant-failed", "tenant-inactive"]',
    ]);

    await user.click(screen.getByRole('button', { name: 'Setup' }));
    await user.click(screen.getByRole('checkbox', { name: 'Ready for provisioning' }));

    await waitFor(() => {
      expect(assignmentFilters).toContain('!has(this.status.effective_to_timestamp)');
      expect(tenantListFilters.at(-1)).toContain('this.id in');
    });
    expect(assignmentFilters).not.toContain(undefined);
    expect(assignmentFilters).toContain(
      'this.metadata.tenant in ["tenant-connected", "tenant-pending", "tenant-none", "tenant-failed", "tenant-inactive"]',
    );
  });

  it.each([
    ['pending-tenant', 'Billing pending'],
    ['failed-tenant', 'Billing account not linked'],
    ['inactive-tenant', 'Billing account inactive'],
  ])('renders the %s billing state as a resource status label', async (tenantName, label) => {
    renderTenantList();

    await screen.findByText(CONNECTED_ACCOUNT_NAME);
    const cell = billingCellFor(tenantName);
    expect(cell).toHaveTextContent(label);
    expect(cell?.querySelector('.pf-v6-c-label')).toBeInTheDocument();
  });

  it('shows no warning icon for a connected tenant', async () => {
    renderTenantList();

    await screen.findByText(CONNECTED_ACCOUNT_NAME);
    expect(billingCellFor('connected-tenant')?.querySelector('svg')).toBeNull();
  });

  it('shows no warning icon while the billing accounts are still loading', async () => {
    renderTenantList(BillingProviderState.AVAILABLE, () => new Promise<never>(() => undefined));

    await waitFor(() => {
      expect(billingCellFor('pending-tenant')).toHaveTextContent('Checking billing status…');
    });
    expect(billingCellFor('pending-tenant')?.querySelector('svg')).toBeNull();
  });

  it('links the pending and inactive billing signals to the billing step of the tenant', async () => {
    renderTenantList();

    await screen.findByText(CONNECTED_ACCOUNT_NAME);
    expect(
      within(rowFor('pending-tenant')).getByRole('link', { name: 'Billing pending' }),
    ).toHaveAttribute('href', SETUP_HREF('tenant-pending'));
    expect(
      within(rowFor('inactive-tenant')).getByRole('link', { name: 'Billing pending' }),
    ).toHaveAttribute('href', SETUP_HREF('tenant-inactive'));
    expect(
      within(rowFor('unlinked-tenant')).queryByRole('link', { name: 'Billing pending' }),
    ).not.toBeInTheDocument();
    expect(
      within(rowFor('failed-tenant')).queryByRole('link', { name: 'Billing pending' }),
    ).not.toBeInTheDocument();
    expect(
      within(rowFor('connected-tenant')).queryByRole('link', { name: 'Billing pending' }),
    ).not.toBeInTheDocument();
  });

  it('never shows the external billing account ID or the stored free-text ID', async () => {
    renderTenantList();

    await screen.findByText(CONNECTED_ACCOUNT_NAME);

    expect(document.body.textContent).not.toContain(EXTERNAL_ID);
    expect(document.body.textContent).not.toContain('acct-prod');
    expect(document.body.textContent).not.toContain(LEGACY_ID);
    expect(
      within(rowFor('connected-tenant')).queryByRole('button', { name: /billing ID for/ }),
    ).not.toBeInTheDocument();
  });

  it('shows the not-linked state and the free-text ID for a tenant without an assignment', async () => {
    renderTenantList();

    expect(await screen.findByText(UNLINKED_ID)).toBeInTheDocument();
    expect(within(rowFor('unlinked-tenant')).getByText('Not configured')).toBeInTheDocument();
    expect(
      within(rowFor('unlinked-tenant')).getByRole('button', {
        name: 'Edit external billing ID for unlinked-tenant',
      }),
    ).toBeInTheDocument();
    expect(within(rowFor('pending-tenant')).queryByText(UNLINKED_ID)).not.toBeInTheDocument();
  });

  it('shows the same billing states in the card view', async () => {
    localStorage.setItem(getViewTypePrefKey('tenants'), 'cards');
    renderTenantList();

    expect(await screen.findByText('Not configured')).toBeInTheDocument();
    expect(screen.getByText(UNLINKED_ID)).toBeInTheDocument();
    const connectedCard = screen
      .getByRole('link', { name: 'connected-tenant' })
      .closest('.pf-v6-c-card');
    expect(connectedCard).not.toBeNull();
    const connectedBillingGroup = within(connectedCard as HTMLElement)
      .getByText('Billing account')
      .closest('.pf-v6-c-description-list__group');
    expect(connectedBillingGroup).not.toBeNull();
    expect(
      within(connectedBillingGroup as HTMLElement).getByText(CONNECTED_ACCOUNT_NAME),
    ).toHaveClass('pf-v6-u-text-break-word');
    expect(connectedBillingGroup?.querySelector('.pf-v6-c-label, svg')).toBeNull();
    expect(connectedCard?.querySelector('.pf-v6-c-card__footer')).toBeNull();
    const setupHrefs = screen
      .getAllByRole('link', { name: 'Billing pending' })
      .map((link) => link.getAttribute('href'));
    expect(setupHrefs).toEqual([SETUP_HREF('tenant-pending'), SETUP_HREF('tenant-inactive')]);
    const pendingCard = screen
      .getByRole('link', { name: 'pending-tenant' })
      .closest('.pf-v6-c-card');
    expect(pendingCard).not.toBeNull();
    const setupLink = within(pendingCard as HTMLElement).getByRole('link', {
      name: 'Billing pending',
    });
    const footer = setupLink.closest('.pf-v6-c-card__footer');
    expect(footer).toBeInTheDocument();
    expect(pendingCard?.querySelector('.pf-v6-c-card__body')).not.toContainElement(setupLink);
    expect(footer?.previousElementSibling).toHaveClass('pf-v6-c-divider');

    const unlinkedCard = screen
      .getByRole('link', { name: 'unlinked-tenant' })
      .closest('.pf-v6-c-card');
    expect(unlinkedCard).not.toBeNull();
    const editBillingIdButton = within(unlinkedCard as HTMLElement).getByRole('button', {
      name: 'Edit external billing ID for unlinked-tenant',
    });
    const externalIdFooter = editBillingIdButton.closest('.pf-v6-c-card__footer');
    expect(externalIdFooter).toBeInTheDocument();
    expect(unlinkedCard?.querySelector('.pf-v6-c-card__body')).not.toContainElement(
      editBillingIdButton,
    );
    expect(externalIdFooter?.previousElementSibling).toHaveClass('pf-v6-c-divider');
    expect(within(unlinkedCard as HTMLElement).getByText('Not configured')).toBeInTheDocument();
    expect(within(unlinkedCard as HTMLElement).getByText(UNLINKED_ID)).toBeInTheDocument();
    expect(document.body.textContent).not.toContain(EXTERNAL_ID);
  });

  it('shows a safe note with the states when the provider is unavailable', async () => {
    renderTenantList(BillingProviderState.UNAVAILABLE);

    expect(await screen.findByText('Billing provider unavailable')).toBeInTheDocument();
    expect(
      screen.getByText(
        'The billing provider did not answer the last check. Account status may be out of date.',
      ),
    ).toBeInTheDocument();
    await waitFor(() => {
      expect(billingCellFor('pending-tenant')).toHaveTextContent('Billing pending');
    });
  });

  it('shows permission-denied backend errors as returned without showing account data', async () => {
    renderTenantList(BillingProviderState.AVAILABLE, () => {
      throw new ConnectError('denied', Code.PermissionDenied);
    });

    expect(await screen.findAllByText('denied')).not.toHaveLength(0);
    expect(screen.queryByText(CONNECTED_ACCOUNT_NAME)).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(EXTERNAL_ID);
  });
});
