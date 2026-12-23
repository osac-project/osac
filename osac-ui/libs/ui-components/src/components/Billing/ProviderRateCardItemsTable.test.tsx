import { create } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  BillingRateMatchOperator,
  CatalogPricingInputSchema,
  ProviderRateCardItemSchema,
} from '@osac/types/private';

import ProviderRateCardItemsTable from './ProviderRateCardItemsTable';
import { renderWithProviders } from '../../test-utils/TestProviders';

const rate = (init: Parameters<typeof create<typeof ProviderRateCardItemSchema>>[1]) =>
  create(ProviderRateCardItemSchema, init);

describe('ProviderRateCardItemsTable', () => {
  it('renders raw conditions, all columns, precise per-second values and matched item links', () => {
    renderWithProviders(
      <ProviderRateCardItemsTable
        items={[
          rate({
            service: 'compute_instance',
            currencyCode: 'USD',
            dimension: 'instance_type',
            resourceConditions: [
              {
                dimension: 'instance_type',
                operator: BillingRateMatchOperator.EQUALS,
                value: 'm6i.large',
              },
              {
                dimension: 'region',
                operator: BillingRateMatchOperator.ANY,
              },
            ],
            rate: { amount: '0.0010000000000000001', unit: 'provider-unit-is-not-rendered' },
            catalogItemMatches: ['small-vm'],
          }),
          rate({
            service: 'cluster',
            currencyCode: 'INR',
            dimension: 'node_count',
            rate: { amount: '1', unit: 'second' },
            catalogItemMatches: ['basic-cluster'],
          }),
        ]}
        catalogInputs={[
          create(CatalogPricingInputSchema, {
            service: 'compute_instance',
            dimension: 'instance_type',
            value: 'm6i.large',
            catalogItems: [{ id: 'vm-1', name: 'small-vm', title: 'Small VM' }],
          }),
          create(CatalogPricingInputSchema, {
            service: 'cluster',
            dimension: 'node_count',
            value: '3',
            catalogItems: [{ id: 'cluster-1', name: 'basic-cluster', title: 'Basic cluster' }],
          }),
        ]}
      />,
    );

    const table = screen.getByRole('grid', { name: 'Provider rates' });
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((header) => header.textContent),
    ).toEqual([
      'Resource',
      'Condition',
      'Currency',
      'Rate per second',
      'Hourly',
      'Monthly',
      'Catalog items',
    ]);
    expect(within(table).getByText('instance_type')).toBeInTheDocument();
    expect(within(table).getByText('instance_type = m6i.large, region Any')).toBeInTheDocument();
    expect(within(table).getByText('$0.0010000000000000001')).toBeInTheDocument();
    expect(within(table).getByText('$3.60')).toBeInTheDocument();
    expect(within(table).getByText('$2,628.00')).toBeInTheDocument();
    expect(within(table).getByRole('link', { name: 'small-vm' })).toHaveAttribute(
      'href',
      '/catalog/vms/vm-1',
    );
    expect(within(table).getByRole('link', { name: 'basic-cluster' })).toHaveAttribute(
      'href',
      '/catalog/clusters/cluster-1',
    );
    expect(within(table).getAllByText('Derived by OSAC')).toHaveLength(4);
    expect(within(table).queryByText('provider-unit-is-not-rendered')).not.toBeInTheDocument();
  });

  it('keeps unmatched rows, names the dimension with all configurations, and leaves unmatched names plain', () => {
    renderWithProviders(
      <ProviderRateCardItemsTable
        items={[
          rate({
            service: 'cluster',
            currencyCode: 'EUR',
            dimension: 'node_count',
            rate: { amount: 'invalid-amount' },
            catalogItemMatches: [],
          }),
          rate({
            service: 'cluster',
            currencyCode: 'EUR',
            dimension: 'version',
            rate: { amount: '1' },
            catalogItemMatches: ['missing-item'],
          }),
        ]}
        catalogInputs={[]}
      />,
    );

    expect(screen.getByText('node_count')).toBeInTheDocument();
    expect(screen.getAllByText('All configurations')).toHaveLength(2);
    expect(screen.getByText('Not in catalog')).toBeInTheDocument();
    expect(screen.getByText('missing-item')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'missing-item' })).not.toBeInTheDocument();
    expect(screen.getAllByText('—')).toHaveLength(2);
    expect(screen.getByText('invalid-amount EUR')).toBeInTheDocument();
  });

  it('renders many matches and long condition lists without dropping entries', () => {
    const catalogItemMatches = Array.from({ length: 12 }, (_, index) => `item-${index}`);
    const resourceConditions = Array.from({ length: 16 }, (_, index) => ({
      dimension: `dimension-${index}`,
      operator: BillingRateMatchOperator.EQUALS,
      value: `value-${index}`,
    }));
    renderWithProviders(
      <ProviderRateCardItemsTable
        items={[
          rate({
            service: 'compute_instance',
            currencyCode: 'XYZ9',
            dimension: 'instance_type',
            resourceConditions,
            rate: { amount: '2' },
            catalogItemMatches,
          }),
        ]}
        catalogInputs={[]}
      />,
    );

    expect(
      screen.getByText(
        resourceConditions
          .map((condition) => `${condition.dimension} = ${condition.value}`)
          .join(', '),
      ),
    ).toBeInTheDocument();
    for (const name of catalogItemMatches) {
      expect(screen.getByText(name)).toBeInTheDocument();
    }
    expect(screen.getByText('2 XYZ9')).toBeInTheDocument();
  });
});
