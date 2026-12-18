import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { TenantsListResponse } from '@osac/types/private';
import { BillingProviderState, TenantsListResponseSchema } from '@osac/types/private';
import { mockQueryResult } from '@osac/ui-components/test-utils/query';

import TenantListPage from './TenantListPage';
import type { TenantBilling } from './useTenantBilling';
import { useTenantBilling } from './useTenantBilling';
import { renderWithProviders } from '../../test-utils/TestProviders';

vi.mock('../../api/use-resource', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/use-resource')>();
  return { ...actual, useListResource: vi.fn() };
});

vi.mock('./useTenantBilling', () => ({ useTenantBilling: vi.fn() }));

const { useListResource } = await import('../../api/use-resource');

const makeBilling = (overrides: Partial<TenantBilling> = {}): TenantBilling =>
  ({
    configured: true,
    isProviderUnavailable: false,
    providerState: BillingProviderState.AVAILABLE,
    providerStatusIsLoading: false,
    providerStatusError: null,
    providerName: 'M360',
    accounts: [],
    assignments: [],
    listError: null,
    isLoading: false,
    refetchAccounts: () => Promise.resolve({} as never),
    refetchAssignments: () => Promise.resolve({} as never),
    ...overrides,
  }) as TenantBilling;

const renderPage = (routerEntries?: string[]) =>
  renderWithProviders(<TenantListPage />, { routerEntries });

describe('TenantListPage setup filters', () => {
  beforeEach(() => {
    localStorage.clear();
    vi.mocked(useTenantBilling).mockReturnValue(makeBilling());
    vi.mocked(useListResource).mockImplementation(
      () =>
        mockQueryResult<TenantsListResponse>({
          data: create(TenantsListResponseSchema, { items: [], total: 0 }),
          isLoading: false,
          error: null,
        }) as never,
    );
  });

  it('enables Needs billing setup after billing lists settle, even with no ready tenant IDs', async () => {
    const { user } = renderPage();

    await user.click(await screen.findByRole('button', { name: 'All setup states' }));

    expect(await screen.findByRole('checkbox', { name: 'Needs billing setup' })).toBeEnabled();
  });

  it('disables Needs billing setup only while billing data is loading and explains why', async () => {
    vi.mocked(useTenantBilling).mockReturnValue(makeBilling({ isLoading: true }));
    const { user } = renderPage();

    await user.click(await screen.findByRole('button', { name: 'All setup states' }));

    const billingOption = await screen.findByText('Needs billing setup', { exact: true });
    expect(billingOption.closest('li')).toHaveClass('pf-m-disabled');
    expect(screen.getByText('Loading...')).toBeInTheDocument();
  });

  it('shows active filters in the filter-specific empty state', async () => {
    renderPage(['/?state=pending&setup=needs-identity-provider&search=no-such-tenant']);

    expect(
      await screen.findByRole('heading', { name: 'No tenants match your filters', level: 2 }),
    ).toBeInTheDocument();
    const emptyStateBody = screen.getByText(
      'Try a different status, setup state, or search term.',
    ).parentElement;

    expect(emptyStateBody).toHaveTextContent('Pending activation');
    expect(emptyStateBody).toHaveTextContent('Needs identity provider');
    expect(emptyStateBody).toHaveTextContent('Search tenants: no-such-tenant');
  });
});
