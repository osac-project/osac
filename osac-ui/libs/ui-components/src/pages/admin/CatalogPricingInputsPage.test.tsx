import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { BillingProviderState, CatalogPricingInputSchema } from '@osac/types/private';

import { CatalogPricingInputsPage } from './CatalogPricingInputsPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const input = (value: string) =>
  create(CatalogPricingInputSchema, {
    service: 'compute_instance',
    dimension: 'instance_type',
    value,
    catalogItems: [{ id: 'vm-small', name: 'small', title: 'Small VM', published: false }],
  });

describe('CatalogPricingInputsPage', () => {
  it('loads inventory while billing is not configured and does not request billing status', async () => {
    const onBillingProviderStatusGet = vi.fn(() => ({
      object: { state: BillingProviderState.NOT_CONFIGURED },
    }));

    const { user } = renderWithProviders(<CatalogPricingInputsPage />, {
      apiFixtures: { catalogPricingInputs: [input('m6i.large')] },
      transportOverrides: { onBillingProviderStatusGet },
    });

    const itemRow = await screen.findByRole('row', { name: /Small VM/ });
    expect(within(itemRow).getByRole('link', { name: 'Small VM' })).toHaveAttribute(
      'href',
      '/catalog/vms/vm-small',
    );
    await user.click(within(itemRow).getByRole('button'));
    expect(await screen.findByText('m6i.large')).toBeInTheDocument();
    expect(onBillingProviderStatusGet).not.toHaveBeenCalled();
  });

  it('loads every inventory page when total exceeds the first page size', async () => {
    const requests: { offset?: number; limit?: number }[] = [];
    const { user } = renderWithProviders(<CatalogPricingInputsPage />, {
      transportOverrides: {
        onCatalogPricingInputsList: (request) => {
          requests.push(request);
          return request.offset === 0
            ? { size: 1, total: 2, items: [input('m6i.large')] }
            : { size: 1, total: 2, items: [input('c7i.large')] };
        },
      },
    });

    const itemRow = await screen.findByRole('row', { name: /Small VM/ });
    await user.click(within(itemRow).getByRole('button'));
    expect(await screen.findByText('m6i.large, c7i.large')).toBeInTheDocument();
    expect(requests.map(({ offset, limit }) => ({ offset, limit }))).toEqual([
      { limit: 100, offset: 0 },
      { limit: 100, offset: 1 },
    ]);
  });

  it('does not call the private inventory API for a non-admin', async () => {
    const onCatalogPricingInputsList = vi.fn(() => ({ size: 0, total: 0, items: [] }));

    renderWithProviders(<CatalogPricingInputsPage />, {
      session: { role: 'tenant-admin' },
      transportOverrides: { onCatalogPricingInputsList },
    });

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(onCatalogPricingInputsList).not.toHaveBeenCalled();
  });

  it('shows a safe error state without rendering raw error bodies', async () => {
    const privateBody =
      'provider_rule_id=rule-secret rate_card_id=card-secret service_id=service-secret native_account_id=native-secret external_billing_account_id=external-secret';

    renderWithProviders(<CatalogPricingInputsPage />, {
      transportOverrides: {
        onCatalogPricingInputsList: () => {
          throw new ConnectError(privateBody, Code.Internal);
        },
      },
    });

    expect(await screen.findByText('Unable to load catalog inventory')).toBeInTheDocument();
    await waitFor(() => {
      expect(document.body).not.toHaveTextContent(privateBody);
      expect(document.body).not.toHaveTextContent('rule-secret');
      expect(document.body).not.toHaveTextContent('card-secret');
      expect(document.body).not.toHaveTextContent('service-secret');
      expect(document.body).not.toHaveTextContent('native-secret');
      expect(document.body).not.toHaveTextContent('external-secret');
    });
  });
});
