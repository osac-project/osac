import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import {
  BillingProviderState,
  BillingProviderStatusSchema,
  type Tenant,
  TenantSchema,
  TenantState,
} from '@osac/types/private';
import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '@osac/ui-components/test-utils/createMockConnectTransport';

import TenantListPage from './TenantListPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const createTransport = (
  tenants: Tenant[] = [],
  onBillingAccountsList?: MockTransportOverrides['onBillingAccountsList'],
) =>
  createMockConnectTransport(
    { tenants },
    {
      onTenantList: () => ({ items: tenants }),
      onBillingProviderStatusGet: () => ({
        object: create(BillingProviderStatusSchema, {
          state: BillingProviderState.AVAILABLE,
          providerKey: 'm360',
        }),
      }),
      onBillingAccountsList: onBillingAccountsList ?? (() => ({ items: [] })),
      onTenantBillingAssignmentsList: () => ({ items: [] }),
    },
  );

const renderPage = (routerEntries?: string[], transport = createTransport()) =>
  renderWithProviders(<TenantListPage />, { routerEntries, transport });

describe('TenantListPage setup filters', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('enables Needs billing setup after billing lists settle, even with no ready tenant IDs', async () => {
    const { user } = renderPage();

    await user.click(await screen.findByRole('button', { name: 'Setup' }));

    expect(await screen.findByRole('checkbox', { name: 'Needs billing setup' })).toBeEnabled();
  });

  it('disables Needs billing setup while billing data is loading', async () => {
    const transport = createTransport([], () => new Promise<never>(() => undefined));
    const { user } = renderPage(undefined, transport);

    await user.click(await screen.findByRole('button', { name: 'Setup' }));

    expect(await screen.findByRole('checkbox', { name: 'Needs billing setup' })).toBeDisabled();
  });

  it('shows active state, setup and search filters in the empty state', async () => {
    renderPage(['/?state=pending&setup=needs-identity-provider&search=no-such-tenant']);

    expect(
      await screen.findByRole('heading', { name: 'No tenants match your filters', level: 2 }),
    ).toBeInTheDocument();
    const emptyStateBody = screen.getByText(
      'Try a different status, setup state, or search term.',
    ).parentElement;

    expect(emptyStateBody).toHaveTextContent('Pending');
    expect(emptyStateBody).toHaveTextContent('Needs identity provider');
    expect(emptyStateBody).toHaveTextContent('Search tenants: no-such-tenant');
  });

  it('shows billing list errors instead of a no-match state for billing-dependent filters', async () => {
    const transport = createTransport([], () => {
      throw new ConnectError('billing list denied', Code.PermissionDenied);
    });
    renderPage(['/?setup=needs-billing'], transport);

    expect(await screen.findByText('billing list denied')).toBeInTheDocument();
    expect(
      screen.queryByRole('heading', { name: 'No tenants match your filters', level: 2 }),
    ).not.toBeInTheDocument();
  });

  it('keeps state-filtered tenant results usable when billing lists fail', async () => {
    const tenant = create(TenantSchema, {
      id: 'tenant-a',
      metadata: { name: 'acme' },
      status: { state: TenantState.SYNCED },
    });
    const transport = createTransport([tenant], () => {
      throw new ConnectError('billing list denied', Code.PermissionDenied);
    });
    renderPage(['/?state=synced'], transport);

    expect(await screen.findByText('acme')).toBeInTheDocument();
    await waitFor(() => {
      expect(
        screen.queryByRole('heading', { name: 'No tenants match your filters', level: 2 }),
      ).not.toBeInTheDocument();
    });
  });
});
