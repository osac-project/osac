import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { QueryClient } from '@tanstack/react-query';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import {
  BillingAccountSchema,
  BillingProviderState,
  BillingProviderStatusSchema,
  CatalogPricingInputSchema,
  ProviderRateCardItemSchema,
} from '@osac/types/private';
import type { MockTransportOverrides } from '@osac/ui-components/test-utils/createMockConnectTransport';

import { ProviderRatesPage } from './ProviderRatesPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const PRIVATE_SENTINELS = [
  'provider_rule_id=rule-secret',
  'rate_card_id=card-secret',
  'service_id=service-secret',
  'native_account_id=native-secret',
  'external_billing_account_id=external-secret',
];
const PRIVATE_BODY = PRIVATE_SENTINELS.join(' ');

const rate = (service = 'compute_instance', amount = '0.001', catalogItemMatches: string[] = []) =>
  create(ProviderRateCardItemSchema, {
    service,
    currencyCode: 'USD',
    dimension: 'instance_type',
    resourceConditions: [{ dimension: 'instance_type', value: 'm6i.large' }],
    rate: { amount, unit: 'second' },
    catalogItemMatches,
  });

const billingStatus = (state: BillingProviderState) =>
  create(BillingProviderStatusSchema, { state, message: PRIVATE_BODY });

const encodeStringField = (fieldNumber: number, value: string): number[] => {
  const bytes = [...new TextEncoder().encode(value)];
  return [(fieldNumber << 3) | 2, bytes.length, ...bytes];
};

const billingError = (code: Code, reason?: string) => {
  const error = new ConnectError(PRIVATE_BODY, code);
  if (reason) {
    error.details = [
      { type: 'google.rpc.ErrorInfo', value: new Uint8Array(encodeStringField(1, reason)) },
    ] as unknown as typeof error.details;
  }
  return error;
};

const renderRatesPage = (
  overrides: MockTransportOverrides = {},
  options: { role?: 'admin' | 'tenant-admin'; queryClient?: QueryClient } = {},
) => {
  const requests: { service?: string; currencyCode?: string; tenantId?: string }[] = [];
  const list = vi.fn((request: (typeof requests)[number]) => {
    requests.push(request);
    return (
      overrides.onProviderRateCardItemsList?.(request as never) ?? {
        size: 0,
        total: 0,
        items: [],
      }
    );
  });
  const onTenantList = vi.fn(() => ({
    items: [
      { id: 'tenant-1', metadata: { name: 'Alpha tenant' } },
      { id: 'tenant-2', metadata: { name: 'Beta tenant' } },
    ],
    size: 2,
    total: 2,
  }));
  const transportOverrides: MockTransportOverrides = {
    onBillingProviderStatusGet: () => ({ object: billingStatus(BillingProviderState.AVAILABLE) }),
    onBillingAccountsList: () => ({
      items: [
        create(BillingAccountSchema, {
          status: { displayName: 'Account 1', baseCurrency: 'USD' },
        }),
        create(BillingAccountSchema, {
          status: { displayName: 'Account 2', baseCurrency: 'USD' },
        }),
        create(BillingAccountSchema, {
          status: { displayName: 'Account 3', baseCurrency: 'INR' },
        }),
        create(BillingAccountSchema, { status: { displayName: 'Account 4', baseCurrency: '' } }),
      ],
    }),
    onTenantList,
    ...overrides,
    onProviderRateCardItemsList: list,
  };
  const view = renderWithProviders(<ProviderRatesPage />, {
    transportOverrides,
    session: { role: options.role },
    queryClient: options.queryClient,
  });
  return { ...view, list, requests, onTenantList };
};

describe('ProviderRatesPage', () => {
  it('shows the read-only rates page, help, inventory link and currency prompt without listing rates', async () => {
    const calls = renderRatesPage();

    expect(await screen.findByRole('heading', { name: 'Rates', level: 1 })).toBeInTheDocument();
    expect(calls.list).not.toHaveBeenCalled();
    expect(
      await screen.findByRole('heading', { name: 'Enter a currency to view provider rates' }),
    ).toBeInTheDocument();
    expect(screen.getByText(/Rates are read as per second/)).toBeInTheDocument();
    expect(screen.getByText(/Hourly rates are derived by OSAC using × 3,600/)).toBeInTheDocument();
    expect(
      screen.getByText(/Dimension names and values must match OSAC exactly/),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/Rates are read-only and managed in the billing provider/),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Catalog inventory' })).toHaveAttribute(
      'href',
      '/admin/catalog-inventory',
    );
    expect(screen.queryByRole('link', { name: /M360|provider console/i })).not.toBeInTheDocument();
    expect(calls.list).not.toHaveBeenCalled();
    expect(screen.getByRole('tab', { name: 'Virtual machine' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Cluster' })).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: /Bare metal|Models/i })).not.toBeInTheDocument();
  });

  it('treats a whitespace-only currency as unset without listing rates', async () => {
    const user = userEvent.setup();
    const calls = renderRatesPage();
    const currencyInput = screen.getByRole('textbox', { name: 'Currency code' });
    await user.type(currencyInput, '   ');

    expect(currencyInput).toHaveValue('   ');
    expect(
      await screen.findByRole('heading', { name: 'Enter a currency to view provider rates' }),
    ).toBeInTheDocument();
    expect(screen.queryByRole('grid', { name: 'Provider rates' })).not.toBeInTheDocument();
    expect(calls.list).not.toHaveBeenCalled();
  });

  it('renders rates and links matched catalog items to the correct service detail route', async () => {
    const render = renderWithProviders(<ProviderRatesPage />, {
      apiFixtures: {
        providerRateCardItems: [rate('compute_instance', '0.001', ['small-vm'])],
        catalogPricingInputs: [
          create(CatalogPricingInputSchema, {
            service: 'compute_instance',
            dimension: 'instance_type',
            value: 'm6i.large',
            catalogItems: [{ id: 'vm-1', name: 'small-vm', title: 'Small VM' }],
          }),
        ],
      },
      transportOverrides: {
        onBillingProviderStatusGet: () => ({
          object: billingStatus(BillingProviderState.AVAILABLE),
        }),
      },
    });
    const user = render.user;
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'usd');

    const table = await screen.findByRole('grid', { name: 'Provider rates' });
    expect(within(table).getByText('USD 0.001')).toBeInTheDocument();
    expect(within(table).getByText('3.60', { exact: false })).toBeInTheDocument();
    expect(within(table).getByRole('link', { name: 'small-vm' })).toHaveAttribute(
      'href',
      '/catalog/vms/vm-1',
    );
    expect(
      PRIVATE_SENTINELS.every((sentinel) => !document.body.textContent?.includes(sentinel)),
    ).toBe(true);
  });

  it('keeps rates visible with plain catalog names when inventory lookup fails', async () => {
    const user = userEvent.setup();
    renderRatesPage({
      onProviderRateCardItemsList: () => ({
        size: 1,
        total: 1,
        items: [rate('compute_instance', '0.001', ['small-vm'])],
      }),
      onCatalogPricingInputsList: () => {
        throw new ConnectError(PRIVATE_BODY, Code.Unavailable);
      },
    });
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'USD');

    const table = await screen.findByRole('grid', { name: 'Provider rates' });
    expect(within(table).getByText('small-vm')).toBeInTheDocument();
    expect(within(table).queryByRole('link', { name: 'small-vm' })).not.toBeInTheDocument();
    expect(within(table).getByText('USD 0.001')).toBeInTheDocument();
    expect(document.body.textContent).not.toContain(PRIVATE_BODY);
  });

  it('sends the selected service, canonical currency and tenant as filters', async () => {
    const user = userEvent.setup();
    const calls = renderRatesPage();
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'usd');
    await user.click(screen.getByRole('tab', { name: 'Cluster' }));
    await user.click(screen.getByRole('button', { name: 'Tenant filter' }));
    const requestsAfterOpeningTenantFilter = calls.requests.length;
    await user.click(await screen.findByRole('option', { name: 'Alpha tenant' }));

    await waitFor(() => {
      expect(calls.requests.at(-1)).toMatchObject({
        service: 'cluster',
        currencyCode: 'USD',
        tenantId: 'tenant-1',
      });
    });
    expect(
      calls.requests
        .slice(requestsAfterOpeningTenantFilter)
        .every((request) => request.tenantId === 'tenant-1'),
    ).toBe(true);
  });

  it('shows distinct non-authoritative currency suggestions from billing accounts', async () => {
    renderRatesPage();

    expect(await screen.findByRole('button', { name: 'Currency suggestions' })).toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole('button', { name: 'Currency suggestions' }));
    expect(await screen.findAllByRole('option')).toHaveLength(2);
    expect(
      screen.getByText(/Suggestions are drawn from billing accounts and are not authoritative/),
    ).toBeInTheDocument();
  });

  it('shows a distinct empty state after a successful request with no rows', async () => {
    const user = userEvent.setup();
    renderRatesPage();
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'USD');

    expect(
      await screen.findByRole('heading', { name: 'No provider rates found' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('The provider returned no rates for this service and currency.'),
    ).toBeInTheDocument();
  });

  it('shows billing-not-configured before the currency prompt and makes no rate request', async () => {
    const calls = renderRatesPage({
      onBillingProviderStatusGet: () => ({
        object: billingStatus(BillingProviderState.NOT_CONFIGURED),
      }),
    });

    expect(
      await screen.findByRole('heading', { name: 'Billing is not configured' }),
    ).toBeInTheDocument();
    expect(screen.queryByText('Enter a currency to view provider rates')).not.toBeInTheDocument();
    expect(calls.list).not.toHaveBeenCalled();
  });

  it('shows permission denial from the status check before the currency prompt', async () => {
    const calls = renderRatesPage({
      onBillingProviderStatusGet: () => {
        throw billingError(Code.PermissionDenied);
      },
    });

    expect(await screen.findByRole('heading', { name: 'Permission denied' })).toBeInTheDocument();
    expect(calls.list).not.toHaveBeenCalled();
    expect(document.body.textContent).not.toContain(PRIVATE_BODY);
  });

  it.each([
    {
      label: 'provider unavailable',
      error: billingError(Code.Unavailable),
      heading: 'Provider rates are temporarily unavailable',
      body: 'The billing provider could not return rates. Try again later.',
      currency: 'USD',
    },
    {
      label: 'billing disabled',
      error: billingError(Code.FailedPrecondition, 'BILLING_NOT_CONFIGURED'),
      heading: 'Billing is not configured',
      body: 'Billing is not configured for this deployment.',
      currency: 'USD',
    },
    {
      label: 'permission denied',
      error: billingError(Code.PermissionDenied),
      heading: 'Permission denied',
      body: 'You do not have permission to view provider rates.',
      currency: 'USD',
    },
    {
      label: 'generic failure',
      error: billingError(Code.Internal),
      heading: 'Unable to load provider rates',
      body: 'Provider rates could not be loaded. Try again later.',
      currency: 'USD',
    },
  ])('shows a distinct $label state with safe copy', async ({ error, heading, body, currency }) => {
    const user = userEvent.setup();
    renderRatesPage({
      onProviderRateCardItemsList: () => {
        throw error;
      },
    });
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), currency);

    expect(await screen.findByRole('heading', { name: heading })).toBeInTheDocument();
    expect(screen.getByText(body)).toBeInTheDocument();
    expect(document.body.textContent).not.toContain(PRIVATE_BODY);
    for (const sentinel of PRIVATE_SENTINELS) {
      expect(document.body.textContent).not.toContain(sentinel);
    }
  });

  it('validates a selected tenant with no connected assignment and never retries without its tenant filter', async () => {
    const user = userEvent.setup();
    const calls = renderRatesPage({
      onProviderRateCardItemsList: () => {
        throw billingError(Code.FailedPrecondition, 'BILLING_ACCOUNT_UNAVAILABLE');
      },
    });
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'USD');
    await user.click(screen.getByRole('button', { name: 'Tenant filter' }));
    const requestsAfterOpeningTenantFilter = calls.requests.length;
    await user.click(await screen.findByRole('option', { name: 'Alpha tenant' }));

    expect(
      await screen.findByRole('heading', { name: 'Tenant has no connected billing account' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        'Select a tenant with exactly one connected billing account to filter rates.',
      ),
    ).toBeInTheDocument();
    expect(calls.requests.length).toBeGreaterThan(0);
    expect(
      calls.requests
        .slice(requestsAfterOpeningTenantFilter)
        .every((request) => request.tenantId === 'tenant-1'),
    ).toBe(true);
  });

  it('shows tenant-filter-unavailable when the server does not implement tenant filtering', async () => {
    const user = userEvent.setup();
    renderRatesPage({
      onProviderRateCardItemsList: () => {
        throw billingError(Code.Unimplemented);
      },
    });
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'USD');
    await user.click(screen.getByRole('button', { name: 'Tenant filter' }));
    await user.click(await screen.findByRole('option', { name: 'Alpha tenant' }));

    expect(
      await screen.findByRole('heading', { name: 'Tenant rate filtering is not available' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('This OSAC deployment does not support tenant-filtered rate lookups yet.'),
    ).toBeInTheDocument();
  });

  it('lets rates load when billing-status lookup fails and the currency is set', async () => {
    const user = userEvent.setup();
    const calls = renderRatesPage({
      onBillingProviderStatusGet: () => {
        throw billingError(Code.Unavailable);
      },
    });
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'USD');

    expect(
      await screen.findByRole('heading', { name: 'No provider rates found' }),
    ).toBeInTheDocument();
    expect(calls.list).toHaveBeenCalled();
  });

  it('hides a previously loaded table if a later provider request fails', async () => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } },
    });
    let shouldFail = false;
    renderRatesPage(
      {
        onProviderRateCardItemsList: () => {
          if (shouldFail) {
            throw billingError(Code.Unavailable);
          }
          return { size: 1, total: 1, items: [rate('compute_instance', '0.001')] };
        },
      },
      { queryClient },
    );
    await user.type(screen.getByRole('textbox', { name: 'Currency code' }), 'USD');
    expect(await screen.findByRole('grid', { name: 'Provider rates' })).toBeInTheDocument();

    shouldFail = true;
    await act(async () => {
      await queryClient.invalidateQueries({
        queryKey: ['v1/private/billing/provider_rate_card_items'],
      });
    });

    expect(
      await screen.findByRole('heading', { name: 'Provider rates are temporarily unavailable' }),
    ).toBeInTheDocument();
    expect(screen.queryByRole('grid', { name: 'Provider rates' })).not.toBeInTheDocument();
    expect(screen.queryByText('USD 0.001')).not.toBeInTheDocument();
  });

  it('does not call private APIs for a non-admin', async () => {
    const status = vi.fn(() => ({ object: billingStatus(BillingProviderState.AVAILABLE) }));
    const catalog = vi.fn(() => ({ size: 0, total: 0, items: [] }));
    const accounts = vi.fn(() => ({ items: [] }));
    const calls = renderRatesPage(
      {
        onBillingProviderStatusGet: status,
        onCatalogPricingInputsList: catalog,
        onBillingAccountsList: accounts,
      },
      { role: 'tenant-admin' },
    );

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(calls.list).not.toHaveBeenCalled();
    expect(calls.onTenantList).not.toHaveBeenCalled();
    expect(status).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
    expect(accounts).not.toHaveBeenCalled();
  });
});
