import { Route, Routes } from 'react-router-dom';
import { type MessageInitShape, create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { Secrets } from '@osac/types';
import {
  BillingAccountSchema,
  BillingAccountState,
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatusSchema,
  TenantBillingAssignmentConnectionState,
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
import { tenantDetailsPath } from '../routes';

const EXTERNAL_ID = 'ext-id-details-7f3a9c21';
const LEGACY_ID = 'LEGACY-ID-456';
const UNLINKED_ID = 'UNLINKED-ID-789';
const RAW_PROVIDER_TEXT = 'Billing backend returned an error.';
const CONNECTED_LABEL = 'Linked M360 billing account: Production account';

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
  }: {
    status?: BillingProviderState;
    overrides?: MockTransportOverrides;
    locationState?: unknown;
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
  const view = renderWithProviders(
    <Routes>
      <Route path="/admin/tenants/:id" element={<TenantDetailsPage />} />
      <Route path="/admin/tenants/:id/edit" element={<h1>Edit tenant route</h1>} />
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

describe('TenantDetailsPage billing', () => {
  it('groups tenant status, domains, registered time, and billing under Overview', async () => {
    const { rpcSpy } = renderDetails('tenant-connected');

    const overview = await screen.findByRole('region', { name: 'Overview' });

    expect(within(overview).getByText('Status')).toBeInTheDocument();
    expect(within(overview).getByText('Active')).toBeInTheDocument();
    expect(within(overview).getByText('Setup status')).toBeInTheDocument();
    expect(within(overview).getByText('Ready for provisioning')).toBeInTheDocument();
    expect(screen.getAllByText('Active')).toHaveLength(2);
    expect(within(overview).queryByText('Synced')).not.toBeInTheDocument();
    expect(within(overview).getByText('Domains')).toBeInTheDocument();
    expect(within(overview).getByText('connected.example.com')).toBeInTheDocument();
    expect(within(overview).getByText('Registered')).toBeInTheDocument();
    expect(
      within(overview)
        .getAllByRole('time')
        .map((timestamp) => timestamp.getAttribute('datetime')),
    ).toContain('2026-06-18T13:00:00.000Z');
    expect(within(overview).getByText('Billing')).toBeInTheDocument();
    expect(within(overview).getByText(CONNECTED_LABEL)).toBeInTheDocument();

    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByRole('list', { name: 'Tenant setup steps' })).toBeInTheDocument();
    expect(within(setup).getByText('Tenant created')).toBeInTheDocument();
    expect(within(setup).getByRole('time')).toHaveAttribute('datetime', '2026-06-18T13:00:00.000Z');
    expect(within(setup).getByText('Billing account')).toBeInTheDocument();
    expect(within(setup).getByText('Production account')).toBeInTheDocument();
    expect(within(setup).getByText('Identity provider')).toBeInTheDocument();
    expect(within(setup).getByText(/connected-idp/)).toBeInTheDocument();
    expect(within(setup).getByText('Synced · connected-idp')).toBeInTheDocument();
    expect(
      within(setup).getAllByText('Complete', { selector: '.pf-v6-screen-reader' }),
    ).toHaveLength(3);
    expect(setup.textContent).toMatch(
      /Tenant created[\s\S]*Billing account[\s\S]*Identity provider/,
    );
    expect(document.body.textContent).not.toContain('SAML');
    expect(document.body.textContent).not.toContain('Provider admin');
    expect(screen.queryByText('Credentials')).not.toBeInTheDocument();
    expect(
      rpcSpy.mock.calls.some(
        ([method]) =>
          method.parent.typeName === Secrets.typeName && method.name.toLowerCase() === 'get',
      ),
    ).toBe(false);
  });

  it('opens the Actions menu with Edit and Remove and keeps the removal confirmation', async () => {
    const user = userEvent.setup();
    renderDetails('tenant-connected');

    await user.click(await screen.findByRole('button', { name: 'Actions' }));

    expect(screen.getByRole('menuitem', { name: 'Edit' })).toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Remove' })).not.toHaveAttribute(
      'aria-disabled',
      'true',
    );
    await user.click(screen.getByRole('menuitem', { name: 'Remove' }));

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

  it('shows the connected account and its interval without the external ID', async () => {
    const { calls, rpcSpy } = renderDetails('tenant-connected');

    expect(await screen.findByText(CONNECTED_LABEL)).toBeInTheDocument();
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
    expect(within(setup).getByText('Billing not linked yet')).toBeInTheDocument();
    expect(
      within(setup).getByText('In progress', { selector: '.pf-v6-screen-reader' }),
    ).toBeInTheDocument();
    expect(within(setup).getByText(/Failed.*failed-idp/)).toBeInTheDocument();
    expect(
      within(setup).getByText('Failed', { selector: '.pf-v6-screen-reader' }),
    ).toBeInTheDocument();
    expect(screen.getByText('External billing ID')).toBeInTheDocument();
    expect(screen.getByText(UNLINKED_ID)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Link billing account' })).not.toBeInTheDocument();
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

  it('shows Billing setup needed consistently in the details header and Overview without an assignment', async () => {
    renderDetails('tenant-unlinked-synced');

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).getByText('Billing setup needed')).toBeInTheDocument();
    expect(within(overview).getByText('Needs billing setup')).toBeInTheDocument();
    expect(screen.getAllByText('Billing setup needed')).toHaveLength(2);
    const setup = screen.getByRole('region', { name: 'Tenant setup' });
    expect(within(setup).getByText('Billing not linked yet')).toBeInTheDocument();
    expect(
      within(setup).getByText('In progress', { selector: '.pf-v6-screen-reader' }),
    ).toBeInTheDocument();
  });

  it('uses Pending activation for an unspecified IDP state, not the billing-loading label', async () => {
    renderDetails('tenant-unspecified');

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).getByText('Pending activation')).toBeInTheDocument();
    expect(screen.getAllByText('Pending activation')).toHaveLength(2);
    expect(
      screen.queryByText('Unspecified', { selector: '.pf-v6-c-label__text' }),
    ).not.toBeInTheDocument();
    expect(screen.getByText('Needs identity provider')).toBeInTheDocument();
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
    expect(
      within(overview).getByText('Billing unavailable', { selector: '.pf-v6-c-label__text' }),
    ).toBeInTheDocument();
    expect(within(overview).getByText('Billing status unavailable')).toBeInTheDocument();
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
    expect(
      within(setup).getAllByText('In progress', { selector: '.pf-v6-screen-reader' }),
    ).toHaveLength(2);
    expect(screen.getByText('Needs identity provider')).toBeInTheDocument();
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

    expect(await screen.findByText('External billing ID')).toBeInTheDocument();
    expect(screen.getByText(LEGACY_ID)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Reassign' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Link billing account' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Complete billing setup' })).not.toBeInTheDocument();
    expect(screen.queryByText('Effective interval')).not.toBeInTheDocument();
    const setup = await screen.findByRole('region', { name: 'Tenant setup' });
    expect(within(setup).queryByText('Billing account')).not.toBeInTheDocument();
    expect(
      within(setup).getAllByText('Complete', { selector: '.pf-v6-screen-reader' }),
    ).toHaveLength(2);
    expect(screen.getByText('Ready for provisioning')).toBeInTheDocument();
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
    expect(within(overview).getByText('Billing status unavailable')).toBeInTheDocument();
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
          operation: 'updated',
          message: 'restore refused',
          unrestoredExternalBillingId: UNLINKED_ID,
        },
      },
    });

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(
      within(overview).getByText(
        'Tenant saved, but the stored external billing ID was not restored',
      ),
    ).toBeInTheDocument();
    expect(within(overview).getByText(/restore refused/)).toBeInTheDocument();
    expect(within(overview).getByRole('link', { name: 'Billing page' })).toHaveAttribute(
      'href',
      '/admin/billing',
    );
  });
});
