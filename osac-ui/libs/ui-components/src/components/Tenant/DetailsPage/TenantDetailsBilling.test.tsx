import { Link, Route, Routes } from 'react-router-dom';
import { type MessageInitShape, create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatusSchema,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentReason,
  TenantBillingAssignmentSchema,
  TenantBillingAssignments,
  type TenantBillingAssignmentsUpdateRequest,
  TenantSchema,
  TenantState,
} from '@osac/types/private';
import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '@osac/ui-components/test-utils/createMockConnectTransport';

import TenantDetailsPage from './TenantDetailsPage';
import { renderWithProviders } from '../../../test-utils/TestProviders';
import { TENANTS_LIST_PATH, tenantDetailsPath } from '../routes';

const EXTERNAL_ID = 'ext-id-details-7f3a9c21';
const LEGACY_ID = 'LEGACY-ID-456';
const UNLINKED_ID = 'UNLINKED-ID-789';
const RAW_PROVIDER_TEXT = 'Billing backend returned an error.';
const CONNECTED_ACCOUNT_NAME = 'Production account';

const assignedFrom = timestampFromDate(new Date('2026-10-01T00:00:00Z'));

const accounts = [
  create(BillingAccountSchema, {
    id: 'acct-prod',
    status: {
      displayName: 'Production account',
      baseCurrency: 'USD',
      state: BillingAccountState.ACTIVE,
    },
  }),
  create(BillingAccountSchema, {
    id: 'acct-pending',
    status: {
      displayName: 'Pending account',
      baseCurrency: 'GBP',
      state: BillingAccountState.ACTIVE,
      externalBillingAccountId: EXTERNAL_ID,
    },
  }),
  create(BillingAccountSchema, {
    id: 'acct-spare',
    status: {
      displayName: 'Spare account',
      baseCurrency: 'EUR',
      state: BillingAccountState.ACTIVE,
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

const assignments = [
  create(TenantBillingAssignmentSchema, {
    id: 'a-connected',
    metadata: { name: 'billing-tenant-connected', tenant: 'tenant-connected' },
    spec: { billingAccount: { id: 'acct-prod' } },
    status: {
      connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
      effectiveFromTimestamp: assignedFrom,
    },
  }),
  create(TenantBillingAssignmentSchema, {
    id: 'a-pending',
    metadata: { name: 'billing-tenant-pending', tenant: 'tenant-pending' },
    spec: { billingAccount: { id: 'acct-pending' } },
    status: {
      connectionState: TenantBillingAssignmentConnectionState.PENDING,
      reason: TenantBillingAssignmentReason.MANUAL_PROVIDER_REMEDIATION,
      effectiveFromTimestamp: assignedFrom,
      message: `BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED: ${RAW_PROVIDER_TEXT}`,
    },
  }),
];

const tenants = [
  create(TenantSchema, {
    id: 'tenant-connected',
    metadata: {
      name: 'connected-tenant',
      creationTimestamp: timestampFromDate(new Date('2026-06-18T13:00:00Z')),
    },
    spec: { domains: ['connected.example.com'], externalBillingId: LEGACY_ID },
    status: { state: TenantState.SYNCED, idpTenantName: 'connected-idp' },
  }),
  create(TenantSchema, {
    id: 'tenant-pending',
    metadata: { name: 'pending-tenant' },
    spec: { domains: ['pending.example.com'] },
    status: { state: TenantState.PENDING, idpTenantName: 'pending-idp' },
  }),
  create(TenantSchema, {
    id: 'tenant-none',
    metadata: { name: 'unlinked-tenant' },
    spec: { domains: ['unlinked.example.com'], externalBillingId: UNLINKED_ID },
    status: { state: TenantState.FAILED, idpTenantName: 'failed-idp' },
  }),
  create(TenantSchema, {
    id: 'tenant-unlinked-synced',
    metadata: { name: 'unlinked-synced-tenant' },
    spec: { domains: ['unlinked-synced.example.com'] },
    status: { state: TenantState.SYNCED, idpTenantName: 'unlinked-synced-idp' },
  }),
  create(TenantSchema, {
    id: 'tenant-unspecified',
    metadata: { name: 'unspecified-tenant' },
    status: { state: TenantState.UNSPECIFIED },
  }),
];

const billingError = (code: Code) => new ConnectError(RAW_PROVIDER_TEXT, code);

type TenantBillingAssignmentInit = MessageInitShape<typeof TenantBillingAssignmentSchema>;

const savedAssignment = (
  object: TenantBillingAssignmentInit | undefined,
  connectionState: TenantBillingAssignmentConnectionState,
) => ({
  object: create(TenantBillingAssignmentSchema, {
    id: object?.id,
    metadata: object?.metadata,
    spec: object?.spec,
    status: { connectionState },
  }),
});

const renderDetails = (
  tenantId: string,
  {
    status = BillingProviderState.AVAILABLE,
    overrides = {},
    locationState,
    showTenantSwitcher = false,
  }: {
    status?: BillingProviderState;
    overrides?: MockTransportOverrides;
    locationState?: unknown;
    showTenantSwitcher?: boolean;
  } = {},
) => {
  const calls = { accounts: 0, assignments: 0 };
  const updates: TenantBillingAssignmentsUpdateRequest[] = [];
  const transport = createMockConnectTransport(
    { tenants },
    {
      onBillingProviderStatusGet: () =>
        overrides.onBillingProviderStatusGet?.() ?? {
          object: create(BillingProviderStatusSchema, { state: status, providerKey: 'm360' }),
        },
      onBillingAccountsList: (req) => {
        calls.accounts += 1;
        return overrides.onBillingAccountsList?.(req) ?? { items: accounts };
      },
      onTenantBillingAssignmentsList: (req) => {
        calls.assignments += 1;
        return overrides.onTenantBillingAssignmentsList?.(req) ?? { items: assignments };
      },
      onTenantBillingAssignmentUpdate: (req) => {
        updates.push(req);
        return (
          overrides.onTenantBillingAssignmentUpdate?.(req) ??
          savedAssignment(req.object, TenantBillingAssignmentConnectionState.CONNECTED)
        );
      },
    },
  );
  const rpcSpy = vi.spyOn(transport, 'unary');
  const detailsPage = showTenantSwitcher ? (
    <>
      <Link to={tenantDetailsPath('tenant-connected')}>Switch tenant</Link>
      <TenantDetailsPage />
    </>
  ) : (
    <TenantDetailsPage />
  );
  const view = renderWithProviders(
    <Routes>
      <Route path="/admin/tenants/:id" element={detailsPage} />
      <Route path="/admin/tenants/:id/edit" element={<h1>Edit tenant route</h1>} />
      <Route path={TENANTS_LIST_PATH} element={<h1>Tenants list route</h1>} />
    </Routes>,
    { transport, routerEntries: [{ pathname: tenantDetailsPath(tenantId), state: locationState }] },
  );
  return { ...view, calls, updates, rpcSpy };
};

const billingRpcNames = (rpcSpy: ReturnType<typeof renderDetails>['rpcSpy']) =>
  rpcSpy.mock.calls
    .map(([method]) => `${method.parent.typeName}.${method.name.toLowerCase()}`)
    .filter((name) =>
      [BillingAccounts, TenantBillingAssignments].some((service) =>
        name.startsWith(`${service.typeName}.`),
      ),
    );

const countOccurrences = (text: string, needle: string) => text.split(needle).length - 1;
const setupStepLabels = (setup: HTMLElement) =>
  within(setup)
    .getAllByRole('listitem')
    .map((step) => step.getAttribute('aria-label') ?? '');

describe('TenantDetailsPage billing', () => {
  it('keeps tenant status in the header and shows domains, registered time, and billing under Overview', async () => {
    renderDetails('tenant-connected');

    const overview = await screen.findByRole('region', { name: 'Overview' });

    expect(within(overview).queryByText('Status')).not.toBeInTheDocument();
    expect(within(overview).queryByText('Setup status')).not.toBeInTheDocument();
    expect(within(overview).queryByText('Ready for provisioning')).not.toBeInTheDocument();
    expect(screen.getByText('Synced')).toBeInTheDocument();
    expect(within(overview).getByText('Domains')).toBeInTheDocument();
    expect(within(overview).getByText('connected.example.com')).toBeInTheDocument();
    expect(within(overview).getByText('Registered')).toBeInTheDocument();
    expect(
      within(overview)
        .getAllByRole('time')
        .map((timestamp) => timestamp.getAttribute('datetime')),
    ).toContain('2026-06-18T13:00:00.000Z');
    expect(within(overview).getByText('Billing')).toBeInTheDocument();
    expect(within(overview).getByText(CONNECTED_ACCOUNT_NAME)).toBeInTheDocument();
    expect(
      within(overview).queryByRole('link', { name: CONNECTED_ACCOUNT_NAME }),
    ).not.toBeInTheDocument();

    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByRole('list', { name: 'Tenant setup steps' })).toBeInTheDocument();
    expect(within(setup).getByText('Tenant created')).toBeInTheDocument();
    expect(within(setup).getByRole('time')).toHaveAttribute('datetime', '2026-06-18T13:00:00.000Z');
    expect(within(setup).getByText('Billing account')).toBeInTheDocument();
    expect(within(setup).getByText(CONNECTED_ACCOUNT_NAME)).toBeInTheDocument();
    expect(
      within(setup).queryByRole('link', { name: CONNECTED_ACCOUNT_NAME }),
    ).not.toBeInTheDocument();
    expect(within(setup).getByText('Identity provider')).toBeInTheDocument();
    expect(within(setup).getByText(/connected-idp/)).toBeInTheDocument();
    expect(within(setup).getByText('Synced · connected-idp')).toBeInTheDocument();
    expect(setupStepLabels(setup).filter((label) => label.includes('Complete'))).toHaveLength(3);
    expect(setup.textContent).toMatch(
      /Tenant created[\s\S]*Billing account[\s\S]*Identity provider/,
    );
    expect(document.body.textContent).not.toContain('SAML');
    expect(document.body.textContent).not.toContain('Provider admin');
  });

  it('reuses the tenant Actions menu with Edit and Delete', async () => {
    const user = userEvent.setup();
    renderDetails('tenant-connected');

    const actionsToggle = await screen.findByRole('button', { name: 'Actions' });
    expect(actionsToggle).toHaveTextContent('Actions');
    await user.click(actionsToggle);

    expect(screen.queryByRole('menuitem', { name: 'View details' })).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Edit' })).toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Delete' })).not.toHaveAttribute(
      'aria-disabled',
      'true',
    );
    await user.click(screen.getByRole('menuitem', { name: 'Delete' }));

    expect(await screen.findByText('Delete connected-tenant?')).toBeInTheDocument();
    expect(
      screen.getByText(
        'This permanently deletes the tenant and all its resources. This action cannot be undone.',
      ),
    ).toBeInTheDocument();
  });

  it('navigates to the tenant edit route from the Actions menu', async () => {
    const user = userEvent.setup();
    renderDetails('tenant-connected');

    await user.click(await screen.findByRole('button', { name: 'Actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Edit' }));

    expect(await screen.findByRole('heading', { name: 'Edit tenant route' })).toBeInTheDocument();
  });

  it('navigates to the tenant list after deleting a tenant from its details page', async () => {
    const user = userEvent.setup();
    renderDetails('tenant-connected');

    await user.click(await screen.findByRole('button', { name: 'Actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
    await user.click(await screen.findByRole('button', { name: /^Delete$/ }));

    expect(await screen.findByRole('heading', { name: 'Tenants list route' })).toBeInTheDocument();
  });

  it('shows the connected account and its interval without the external ID', async () => {
    const { calls, rpcSpy } = renderDetails('tenant-connected');

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).getByText(CONNECTED_ACCOUNT_NAME)).toBeInTheDocument();
    expect(screen.getByText('Effective interval')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Link billing account' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Complete billing setup' })).not.toBeInTheDocument();
    expect(
      screen.queryByRole('region', { name: 'Billing assignment remediation' }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText('External billing ID')).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(LEGACY_ID);
    expect(document.body.textContent).not.toContain(EXTERNAL_ID);
    expect(calls).toEqual({ accounts: 1, assignments: 1 });
    expect(billingRpcNames(rpcSpy).filter((name) => /\.(get|delete)$/.test(name))).toEqual([]);
  });

  it('keeps the free-text ID visible for a tenant without a current assignment', async () => {
    renderDetails('tenant-none');

    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText('Not configured')).toBeInTheDocument();
    expect(
      setupStepLabels(setup).some((label) => label.includes('Billing account, In progress')),
    ).toBe(true);
    expect(
      setupStepLabels(setup).some((label) => label.includes('Identity provider, Failed')),
    ).toBe(true);
    expect(within(setup).getByText(/Failed.*failed-idp/)).toBeInTheDocument();
    expect(screen.getByText('External billing ID')).toBeInTheDocument();
    expect(screen.getByText(UNLINKED_ID)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Link billing account' })).not.toBeInTheDocument();
  });

  it('uses the billing state label when linked account details are unavailable', async () => {
    renderDetails('tenant-connected', {
      overrides: { onBillingAccountsList: () => ({ items: [] }) },
    });

    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText('Details unavailable')).toBeInTheDocument();
    expect(within(setup).queryByText('Not configured')).not.toBeInTheDocument();
  });

  it('resets billing action feedback when the details route switches tenants', async () => {
    const user = userEvent.setup();
    renderDetails('tenant-pending', {
      showTenantSwitcher: true,
      overrides: {
        onTenantBillingAssignmentUpdate: (req) =>
          savedAssignment(req.object, TenantBillingAssignmentConnectionState.PENDING),
      },
    });

    const panel = await screen.findByRole('region', { name: 'Billing assignment remediation' });
    await user.click(within(panel).getByRole('button', { name: 'Re-submit assignment' }));
    expect(await screen.findByText('Assignment re-submitted: Billing pending')).toBeInTheDocument();

    await user.click(screen.getByRole('link', { name: 'Switch tenant' }));

    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText(CONNECTED_ACCOUNT_NAME)).toBeInTheDocument();
    expect(screen.queryByText('Assignment re-submitted: Billing pending')).not.toBeInTheDocument();
  });

  it('opens the billing flow from the details page of a tenant without an assignment', async () => {
    const user = userEvent.setup();
    renderDetails('tenant-none');

    const overview = await screen.findByRole('region', { name: 'Overview' });
    const completeSetup = within(overview).getByRole('link', { name: 'Complete billing setup' });
    expect(completeSetup).toHaveAttribute('href', '/admin/tenants/tenant-none/edit?step=billing');

    const setup = screen.getByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByRole('link', { name: 'Billing account' })).toHaveAttribute(
      'href',
      '/admin/tenants/tenant-none/edit?step=billing',
    );

    await user.click(completeSetup);

    expect(await screen.findByRole('heading', { name: 'Edit tenant route' })).toBeInTheDocument();
  });

  it('keeps lifecycle status in the header and shows billing setup in the stepper', async () => {
    renderDetails('tenant-unlinked-synced');

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).queryByText('Status')).not.toBeInTheDocument();
    expect(within(overview).queryByText('Setup status')).not.toBeInTheDocument();
    expect(screen.getByText('Synced')).toBeInTheDocument();
    const setup = screen.getByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText('Not configured')).toBeInTheDocument();
    expect(
      setupStepLabels(setup).some((label) => label.includes('Billing account, In progress')),
    ).toBe(true);
  });

  it('uses the enum label for an unspecified IDP state, not the billing-loading label', async () => {
    renderDetails('tenant-unspecified');

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).queryByText('Status')).not.toBeInTheDocument();
    expect(screen.getAllByText('Unspecified')).toHaveLength(2);
  });

  it('settles setup status to billing unavailable after provider status errors', async () => {
    renderDetails('tenant-connected', {
      overrides: {
        onBillingProviderStatusGet: () => {
          throw new ConnectError('provider status unavailable', Code.Unavailable);
        },
      },
    });

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).queryByText('Status')).not.toBeInTheDocument();
    expect(within(overview).queryByText('Setup status')).not.toBeInTheDocument();
    expect(screen.queryByText('Checking setup status…')).not.toBeInTheDocument();
    const setup = screen.getByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText('Billing status unavailable')).toBeInTheDocument();
  });

  it('shows pending with the ID in the remediation panel and re-submits explicitly', async () => {
    const user = userEvent.setup();
    const { updates } = renderDetails('tenant-pending', {
      overrides: {
        onTenantBillingAssignmentUpdate: (req) =>
          savedAssignment(req.object, TenantBillingAssignmentConnectionState.PENDING),
      },
    });

    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText('Billing pending')).toBeInTheDocument();
    expect(within(setup).getByText('Pending · pending-idp')).toBeInTheDocument();
    expect(setupStepLabels(setup).filter((label) => label.includes('In progress'))).toHaveLength(2);
    expect(screen.queryByText('Needs identity provider')).not.toBeInTheDocument();
    const panel = await screen.findByRole('region', { name: 'Billing assignment remediation' });
    expect(within(panel).getByRole('button', { name: 'Re-submit assignment' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Link billing account' })).not.toBeInTheDocument();
    expect(within(panel).getByText(EXTERNAL_ID)).toBeInTheDocument();
    expect(countOccurrences(document.body.textContent ?? '', EXTERNAL_ID)).toBe(1);
    expect(document.body.textContent).not.toContain(RAW_PROVIDER_TEXT);
    expect(document.body.textContent).not.toMatch(/provider (was )?updated/i);

    await user.click(within(panel).getByRole('button', { name: 'Re-submit assignment' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('a-pending');
    expect(updates[0].object?.spec?.billingAccount?.id).toBe('acct-pending');
    expect(updates[0].updateMask?.paths).toEqual(['spec.billing_account.id']);
    expect(await screen.findByText('Assignment re-submitted: Billing pending')).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/provider (was )?updated/i);
  });

  it('shows a backend assignment error as returned', async () => {
    const user = userEvent.setup();
    renderDetails('tenant-pending', {
      overrides: {
        onTenantBillingAssignmentUpdate: () => {
          throw billingError(Code.FailedPrecondition);
        },
      },
    });

    const panel = await screen.findByRole('region', { name: 'Billing assignment remediation' });
    await user.click(within(panel).getByRole('button', { name: 'Re-submit assignment' }));

    const errorText = await screen.findByText(RAW_PROVIDER_TEXT);
    expect(errorText.closest('[data-ouia-component-type="PF6/Alert"]')?.textContent).not.toContain(
      EXTERNAL_ID,
    );
    expect(countOccurrences(document.body.textContent ?? '', EXTERNAL_ID)).toBe(1);
  });

  it('keeps the free-text ID and sends no billing requests when billing is off', async () => {
    const { calls, rpcSpy } = renderDetails('tenant-connected', {
      status: BillingProviderState.NOT_CONFIGURED,
    });

    const overview = await screen.findByRole('region', { name: 'Overview' });
    const billingGroup = within(overview)
      .getByText('Billing')
      .closest('.pf-v6-c-description-list__group');
    expect(billingGroup).toHaveTextContent(/Not configured · Complete billing setup/);
    expect(await screen.findByText('External billing ID')).toBeInTheDocument();
    expect(screen.getByText(LEGACY_ID)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Link billing account' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Complete billing setup' })).toHaveAttribute(
      'href',
      '/admin/tenants/tenant-connected/edit?step=billing',
    );
    expect(screen.queryByText('Effective interval')).not.toBeInTheDocument();
    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).queryByText('Billing account')).not.toBeInTheDocument();
    expect(setupStepLabels(setup).filter((label) => label.includes('Complete'))).toHaveLength(2);
    expect(screen.queryByText('Ready for provisioning')).not.toBeInTheDocument();
    expect(calls).toEqual({ accounts: 0, assignments: 0 });
    expect(billingRpcNames(rpcSpy)).toEqual([]);
  });

  it('shows permission-denied backend errors as returned and offers no billing action', async () => {
    renderDetails('tenant-connected', {
      overrides: {
        onBillingAccountsList: () => {
          throw new ConnectError('denied', Code.PermissionDenied);
        },
      },
    });

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).queryByText('Status')).not.toBeInTheDocument();
    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText('Billing status unavailable')).toBeInTheDocument();
    expect(screen.queryByText('Checking setup status…')).not.toBeInTheDocument();
    expect(await screen.findByText('denied')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Link billing account' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Complete billing setup' })).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(EXTERNAL_ID);
  });

  it('renders the wizard restore failure that arrives in the router state', async () => {
    renderDetails('tenant-none', {
      locationState: {
        billingCreationWarning: {
          state: 'failed',
          message: 'restore refused',
          unrestoredExternalBillingId: UNLINKED_ID,
        },
      },
    });

    const warningTitle = await screen.findByText(
      'Tenant saved, but its external billing ID was not restored',
    );
    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(
      within(overview).queryByText('Tenant saved, but its external billing ID was not restored'),
    ).not.toBeInTheDocument();
    expect(warningTitle.closest('.pf-v6-l-grid')).toBeNull();
    expect(warningTitle.compareDocumentPosition(overview)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(screen.getByText(/restore refused/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Edit tenant billing' })).toHaveAttribute(
      'href',
      '/admin/tenants/tenant-none/edit?step=billing',
    );
    expect(screen.getByRole('link', { name: 'Administration > Billing' })).toHaveAttribute(
      'href',
      '/admin/billing',
    );
  });
});
