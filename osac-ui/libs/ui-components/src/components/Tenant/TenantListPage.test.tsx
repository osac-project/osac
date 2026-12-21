import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import type { TFunction } from 'i18next';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { Tenant, TenantsListResponse } from '@osac/types/private';
import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantState,
  Tenants,
} from '@osac/types/private';
import { buildTenantListFilter } from '@osac/ui-components/components/Tenant/utils';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';
import { mockQueryResult } from '@osac/ui-components/test-utils/query';

import TenantListPage from './TenantListPage';
import type { TenantBilling } from './useTenantBilling';
import { renderWithProviders } from '../../test-utils/TestProviders';

vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) =>
  window.setTimeout(() => callback(0), 0),
);

const makeTenant = (id: string, name: string, state?: TenantState, isDeleting = false) =>
  ({
    id,
    metadata: {
      name,
      creationTimestamp: { seconds: BigInt(1717000000), nanos: 0 },
      ...(isDeleting ? { deletionTimestamp: { seconds: BigInt(1717000001), nanos: 0 } } : {}),
    },
    spec: { domains: [`${name}.example.com`] },
    status: state !== undefined ? { state } : undefined,
  }) as Tenant;

const makeListResponse = (items: Tenant[], total?: number): TenantsListResponse =>
  ({
    items,
    total: total ?? items.length,
  }) as TenantsListResponse;

vi.mock('../../api/use-resource', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/use-resource')>();
  return { ...actual, useListResource: vi.fn() };
});

vi.mock('./useTenantBilling', () => ({ useTenantBilling: vi.fn() }));

const { useListResource } = await import('../../api/use-resource');
const { useTenantBilling } = await import('./useTenantBilling');

const mockListResource = (items: Tenant[], total?: number) => {
  vi.mocked(useListResource).mockImplementation((service, request) => {
    if (service !== Tenants) {
      return mockQueryResult<TenantsListResponse>({
        data: makeListResponse([]),
        isLoading: false,
        error: null,
      });
    }
    const limit = request?.limit;
    if (limit === 0) {
      return mockQueryResult<TenantsListResponse>({
        data: makeListResponse([], total ?? items.length),
        isLoading: false,
        error: null,
      });
    }
    return mockQueryResult<TenantsListResponse>({
      data: makeListResponse(items, total ?? items.length),
      isLoading: false,
      error: null,
    });
  });
};

const renderPage = (routerEntries?: string[]) =>
  renderWithProviders(<TenantListPage />, { routerEntries });
const t = ((key: string) => key) as TFunction;

const getTenantListFilter = (): string | undefined => {
  const listCalls = vi.mocked(useListResource).mock.calls.filter(([service, request]) => {
    const { limit } = request as { limit?: number };
    return service === Tenants && limit !== 0;
  });
  const { filter } = (listCalls.at(-1)?.[1] ?? {}) as { filter?: string };
  return filter;
};

const makeBilling = (overrides: Partial<TenantBilling> = {}): TenantBilling =>
  ({
    configured: false,
    isProviderUnavailable: false,
    providerState: BillingProviderState.NOT_CONFIGURED,
    providerStatusIsLoading: false,
    providerStatusError: undefined,
    providerName: 'M360',
    accounts: undefined,
    assignments: undefined,
    listError: undefined,
    isLoading: false,
    refetchAccounts: vi.fn(),
    refetchAssignments: vi.fn(),
    ...overrides,
  }) as TenantBilling;

const activeAccount = create(BillingAccountSchema, {
  id: 'account-a',
  status: { displayName: 'Account A', state: BillingAccountState.ACTIVE },
});

const connectedAssignment = create(TenantBillingAssignmentSchema, {
  id: 'assignment-a',
  metadata: { name: 'assignment-a', tenant: 't-1' },
  spec: { billingAccount: { id: 'account-a' } },
  status: { connectionState: TenantBillingAssignmentConnectionState.CONNECTED },
});

describe('TenantListPage', () => {
  beforeEach(() => {
    localStorage.clear();
    vi.mocked(useTenantBilling).mockReturnValue(makeBilling());
    mockListResource([
      makeTenant('t-1', 'acme', TenantState.SYNCED),
      makeTenant('t-2', 'globex', TenantState.PENDING),
      makeTenant('t-3', 'initech', TenantState.FAILED),
      makeTenant('t-4', 'umbrella'),
    ]);
  });

  it('renders the page title', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Tenants' })).toBeInTheDocument();
    });
    expect(screen.getByRole('link', { name: 'Register tenant' })).toHaveAttribute(
      'href',
      '/admin/tenants/create',
    );
  });

  it('renders tenant rows with names', async () => {
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
    renderPage();

    await waitFor(() => {
      expect(screen.getByText('acme')).toBeInTheDocument();
    });
    expect(screen.getByText('globex')).toBeInTheDocument();
  });

  it('renders lifecycle labels for each tenant', async () => {
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
    renderPage();

    await waitFor(() => {
      expect(screen.getByText('Synced')).toBeInTheDocument();
    });
    expect(screen.getByText('Pending')).toBeInTheDocument();
    expect(screen.getByText('Failed')).toBeInTheDocument();
    expect(screen.getByText('Unspecified')).toBeInTheDocument();
  });

  it('shows a deleting tenant as in progress in the card view', async () => {
    mockListResource([makeTenant('t-1', 'acme', TenantState.SYNCED, true)]);

    renderPage();

    await waitFor(() => {
      expect(screen.getByText('Deleting')).toBeInTheDocument();
    });
    expect(screen.queryByText('Synced')).not.toBeInTheDocument();
  });

  it('shows a deleting tenant as in progress in the list view', async () => {
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
    mockListResource([makeTenant('t-1', 'acme', TenantState.SYNCED, true)]);

    renderPage();

    await waitFor(() => {
      expect(screen.getByText('Deleting')).toBeInTheDocument();
    });
    expect(screen.queryByText('Synced')).not.toBeInTheDocument();
  });
  it('keeps lifecycle labels independent of billing state', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByText('Synced')).toBeInTheDocument();
    });
    expect(screen.getByText('Pending')).toBeInTheDocument();
    expect(screen.getByText('Failed')).toBeInTheDocument();
  });

  it.each([
    ['cards', BillingProviderState.NOT_CONFIGURED, undefined, undefined, 'Synced'],
    ['list', BillingProviderState.NOT_CONFIGURED, undefined, undefined, 'Synced'],
    ['cards', BillingProviderState.AVAILABLE, [activeAccount], [], 'Synced'],
    ['list', BillingProviderState.AVAILABLE, [activeAccount], [], 'Synced'],
    ['cards', BillingProviderState.AVAILABLE, [activeAccount], [connectedAssignment], 'Synced'],
    ['list', BillingProviderState.AVAILABLE, [activeAccount], [connectedAssignment], 'Synced'],
    ['cards', BillingProviderState.UNAVAILABLE, [activeAccount], [], 'Synced'],
    ['list', BillingProviderState.UNAVAILABLE, [activeAccount], [], 'Synced'],
    ['cards', BillingProviderState.UNAVAILABLE, [activeAccount], [connectedAssignment], 'Synced'],
    ['list', BillingProviderState.UNAVAILABLE, [activeAccount], [connectedAssignment], 'Synced'],
  ])(
    'shows lifecycle state %s without applying billing status for provider %s',
    async (view, providerState, accounts, assignments, expected) => {
      localStorage.setItem(getViewTypePrefKey('tenants'), view === 'list' ? 'list' : 'cards');
      mockListResource([makeTenant('t-1', 'acme', TenantState.SYNCED)]);
      vi.mocked(useTenantBilling).mockReturnValue(
        makeBilling({
          configured: providerState !== BillingProviderState.NOT_CONFIGURED,
          providerState,
          accounts,
          assignments,
        }),
      );

      renderPage();

      expect(await screen.findByText(expected)).toBeInTheDocument();
    },
  );

  it('renders primary domain for each tenant', async () => {
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
    renderPage();

    await waitFor(() => {
      expect(screen.getByText('acme.example.com')).toBeInTheDocument();
    });
    expect(screen.getByText('globex.example.com')).toBeInTheDocument();
  });

  it('shows an empty state when no tenants are returned', async () => {
    mockListResource([], 0);

    renderPage();

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No tenants found', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(screen.getByText('No tenants are available yet.')).toBeInTheDocument();
  });

  it.each(['isLoading', 'providerStatusIsLoading'] as const)(
    'keeps the filtered empty state hidden while billing %s',
    async (loadingFlag) => {
      mockListResource([], 0);
      vi.mocked(useTenantBilling).mockReturnValue(makeBilling({ [loadingFlag]: true }));

      const { rerender } = renderPage(['/?setup=ready']);

      expect(
        screen.queryByRole('heading', { name: 'No tenants match your filters', level: 2 }),
      ).not.toBeInTheDocument();

      vi.mocked(useTenantBilling).mockReturnValue(makeBilling());
      rerender(<TenantListPage />);

      expect(
        await screen.findByRole('heading', { name: 'No tenants match your filters', level: 2 }),
      ).toBeInTheDocument();
    },
  );

  it('shows a filter-specific empty state when the search matches nothing', async () => {
    mockListResource([], 2);

    renderPage(['/?search=no-such-tenant']);

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No tenants match your filters', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(
      screen.getByText('Try a different status, setup state, or search term.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear all filters' })).toBeInTheDocument();
  });

  it('renders the name search input', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByPlaceholderText('Search tenants')).toBeInTheDocument();
    });
  });

  it('renders mock status and setup filter labels and options', async () => {
    const { user } = renderPage();

    expect(await screen.findByRole('button', { name: 'State' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Setup' })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'State' }));
    expect(await screen.findByRole('checkbox', { name: 'Synced' })).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Pending' })).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Failed' })).toBeInTheDocument();
    await user.keyboard('{Escape}');

    await user.click(screen.getByRole('button', { name: 'Setup' }));
    expect(
      await screen.findByRole('checkbox', { name: 'Ready for provisioning' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Needs identity provider' })).toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: 'Needs billing setup' })).not.toBeInTheDocument();
  });

  it('offers the billing setup option when billing is configured', async () => {
    vi.mocked(useTenantBilling).mockReturnValue(
      makeBilling({
        configured: true,
        providerState: BillingProviderState.AVAILABLE,
        accounts: [activeAccount],
        assignments: [connectedAssignment],
      }),
    );
    const { user } = renderPage();

    await user.click(await screen.findByRole('button', { name: 'Setup' }));

    expect(
      await screen.findByRole('checkbox', { name: 'Needs billing setup' }),
    ).toBeInTheDocument();
  });

  it('renders the list and card view switcher', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Card view' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'List view' })).toBeInTheDocument();
    });
  });

  describe('filters', () => {
    it('always excludes tenants whose delete is still in progress', async () => {
      renderPage();

      await screen.findByText('acme');

      await waitFor(() => {
        expect(getTenantListFilter()).toBe('this.metadata.deletion_timestamp == null');
      });
    });

    it('sends a CEL filter when filtering tenants by lifecycle state', async () => {
      const { user } = renderPage();

      await screen.findByText('acme');

      await user.click(screen.getByRole('button', { name: 'State' }));
      await user.click(screen.getByRole('checkbox', { name: 'Pending' }));

      const expected = buildTenantListFilter({
        stateFilters: ['pending'],
        setupFilters: [],
        nameSearch: '',
        billing: makeBilling(),
        t,
      });

      await waitFor(() => {
        expect(getTenantListFilter()).toBe(expected);
      });
    });

    it('sends a CEL filter when searching tenants by name', async () => {
      const { user } = renderPage();

      await screen.findByText('acme');

      await user.type(screen.getByRole('textbox', { name: 'Search tenants' }), 'acme');

      const expected = buildTenantListFilter({
        stateFilters: [],
        setupFilters: [],
        nameSearch: 'acme',
        billing: makeBilling(),
        t,
      });

      await waitFor(() => {
        expect(getTenantListFilter()).toBe(expected);
      });
    });

    it('applies status, setup and search filters from URL search params', async () => {
      renderPage(['/?state=pending&setup=needs-identity-provider&search=acme']);

      await waitFor(() => {
        expect(screen.getByRole('textbox', { name: 'Search tenants' })).toHaveValue('acme');
        expect(screen.getAllByText('Pending')).toHaveLength(2);
        expect(screen.getByText('Needs identity provider')).toBeInTheDocument();
      });

      const expected = buildTenantListFilter({
        stateFilters: ['pending'],
        setupFilters: ['needs-identity-provider'],
        nameSearch: 'acme',
        billing: makeBilling(),
        t,
      });

      await waitFor(() => {
        expect(getTenantListFilter()).toBe(expected);
      });
    });

    it('clears search, status and setup filters together', async () => {
      const { user } = renderPage(['/?search=no-such&state=pending&setup=needs-identity-provider']);

      await waitFor(() => {
        expect(screen.getByRole('textbox', { name: 'Search tenants' })).toHaveValue('no-such');
        expect(screen.getAllByText('Pending')).toHaveLength(2);
        expect(screen.getByText('Needs identity provider')).toBeInTheDocument();
      });

      const clearFiltersButtons = await screen.findAllByRole('button', {
        name: 'Clear all filters',
      });
      await user.click(clearFiltersButtons[0]);

      await waitFor(() => {
        expect(screen.getByRole('textbox', { name: 'Search tenants' })).toHaveValue('');
      });
      await waitFor(() => {
        expect(getTenantListFilter()).toBe(
          buildTenantListFilter({
            stateFilters: [],
            setupFilters: [],
            nameSearch: '',
            billing: makeBilling(),
            t,
          }),
        );
      });

      expect(screen.getByRole('button', { name: 'State' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Setup' })).toBeInTheDocument();
    });
  });
});

describe('TenantListPage external billing ID', () => {
  beforeEach(() => {
    localStorage.clear();
    vi.mocked(useTenantBilling).mockReturnValue(makeBilling());
    const withBillingId = {
      ...makeTenant('t-1', 'acme', TenantState.SYNCED),
      spec: { domains: ['acme.example.com'], externalBillingId: 'A00078421' },
    } as Tenant;
    mockListResource([withBillingId, makeTenant('t-2', 'globex', TenantState.SYNCED)]);
  });

  it('shows the stored id with a link to its billing step', async () => {
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
    renderPage();

    await waitFor(() => {
      expect(screen.getByText('A00078421')).toBeInTheDocument();
    });
    expect(
      screen.getByRole('button', { name: 'Edit external billing ID for acme' }),
    ).toBeInTheDocument();
  });

  it('offers to add the id when the tenant has none', async () => {
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
    renderPage();

    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: 'Add external billing ID for globex' }),
      ).toBeInTheDocument();
    });
  });

  it('shows the billing id in the card view', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByText('A00078421')).toBeInTheDocument();
    });
    expect(
      screen.getByRole('button', { name: 'Edit external billing ID for acme' }),
    ).toBeInTheDocument();
  });
});
