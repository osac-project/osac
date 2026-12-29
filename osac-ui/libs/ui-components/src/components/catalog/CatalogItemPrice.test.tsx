import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  type CatalogItemPricing,
  CatalogItemPricingSchema,
  CatalogPriceComponentSchema,
  CatalogPricingStatus,
} from '@osac/types';

import CatalogItemPrice from './CatalogItemPrice';
import { renderWithProviders } from '../../test-utils/TestProviders';

const makePricing = (
  status: CatalogPricingStatus,
  overrides: Partial<
    Pick<CatalogItemPricing, 'components' | 'currencyCode' | 'priceMayVary' | 'asOf'>
  > = {},
) =>
  create(CatalogItemPricingSchema, {
    status,
    currencyCode: 'USD',
    components: [
      create(CatalogPriceComponentSchema, {
        id: 'private-rate-component-id',
        attribute: 'compute',
        amount: '0.0011805555555555556',
        unit: 'second',
        description: 'Compute',
      }),
    ],
    priceMayVary: false,
    asOf: { seconds: BigInt(Date.UTC(2026, 11, 23) / 1000), nanos: 0 },
    ...overrides,
  });

const makeComponent = (amount: string, unit = 'second') =>
  create(CatalogPriceComponentSchema, {
    id: 'private-rate-component-id',
    attribute: 'compute',
    amount,
    unit,
    description: 'Compute',
  });

describe('CatalogItemPrice', () => {
  it('renders one summed current rate with derived hourly and monthly amounts', () => {
    const pricing = makePricing(CatalogPricingStatus.CURRENT, {
      components: [
        create(CatalogPriceComponentSchema, {
          id: 'private-rate-component-id',
          attribute: 'compute',
          amount: '0.0011805555555555556',
          unit: 'second',
          description: 'Compute',
        }),
        create(CatalogPriceComponentSchema, {
          id: 'private-disk-component-id',
          attribute: 'disk',
          amount: '0.0002777777777777778',
          unit: 'second',
          description: 'Storage',
        }),
      ],
      priceMayVary: true,
    });

    const { container } = renderWithProviders(<CatalogItemPrice pricing={pricing} />);

    expect(screen.getByText('$5.25/hr · $3,832.50/mo per instance')).toBeInTheDocument();
    expect(container).not.toHaveTextContent('Compute');
    expect(container).not.toHaveTextContent('Storage');
    expect(container).not.toHaveTextContent('0.0011805555555555556');
    expect(container).not.toHaveTextContent('0.0002777777777777778');
    expect(screen.getByText(/From provider/)).toHaveTextContent('From provider · Dec 23, 2026');
    expect(screen.getByText('OSAC-derived, 730-hour month')).toBeInTheDocument();
    expect(screen.getByText('Provider-configured service rate')).toBeInTheDocument();
    expect(screen.getByText('Price may vary')).toBeInTheDocument();
    expect(container).not.toHaveTextContent('private-rate-component-id');
    expect(container).not.toHaveTextContent('private-disk-component-id');
    expect(container).not.toHaveTextContent(/contract price/i);
  });

  it('sums decimal component amounts exactly before deriving the displayed rates', () => {
    const pricing = makePricing(CatalogPricingStatus.CURRENT, {
      components: [
        makeComponent('10000000000000000.0000027777777777777778'),
        makeComponent('-10000000000000000'),
      ],
    });
    renderWithProviders(<CatalogItemPrice pricing={pricing} />);

    expect(screen.getByText('$0.01/hr · $7.30/mo per instance')).toBeInTheDocument();
  });

  it('shows retained rates with a stale indicator but does not present them as current', () => {
    renderWithProviders(<CatalogItemPrice pricing={makePricing(CatalogPricingStatus.STALE)} />);

    expect(screen.getByText('Stale price')).toBeInTheDocument();
    expect(screen.getByText('$4.25/hr · $3,102.50/mo per instance')).toBeInTheDocument();
    expect(screen.getByText('Previously confirmed by provider')).toBeInTheDocument();
    expect(screen.queryByText(/From provider ·/)).not.toBeInTheDocument();
  });

  it('shows unavailable without rendering component amounts', () => {
    const pricing = makePricing(CatalogPricingStatus.UNAVAILABLE);
    renderWithProviders(<CatalogItemPrice pricing={pricing} />);

    expect(screen.getByText('Price unavailable')).toBeInTheDocument();
    expect(screen.queryByText(/Compute ·/)).not.toBeInTheDocument();
    expect(screen.queryByText(/0\.001180555/)).not.toBeInTheDocument();
    expect(screen.queryByText('$4.25/hr')).not.toBeInTheDocument();
    expect(screen.queryByText('From provider')).not.toBeInTheDocument();
  });

  it('renders a zero-priced component rather than treating it as absent', () => {
    const pricing = makePricing(CatalogPricingStatus.CURRENT, {
      components: [
        create(CatalogPriceComponentSchema, {
          id: 'zero-rate-component-id',
          attribute: 'compute',
          amount: '0',
          unit: 'second',
          description: 'Free tier',
        }),
      ],
    });
    renderWithProviders(<CatalogItemPrice pricing={pricing} />);

    expect(screen.getByText('$0.00/hr · $0.00/mo per instance')).toBeInTheDocument();
  });

  it.each([
    {
      description: 'a non-second component',
      components: [makeComponent('0.001'), makeComponent('0.002', 'hour')],
    },
    { description: 'an unparsable amount', components: [makeComponent('not-a-decimal')] },
    { description: 'an empty component list', components: [] },
  ])('shows no partial amount when there is $description', ({ components }) => {
    const pricing = makePricing(CatalogPricingStatus.CURRENT, { components });
    const { container } = renderWithProviders(<CatalogItemPrice pricing={pricing} />);

    expect(screen.getByText('Price unavailable')).toBeInTheDocument();
    expect(container).not.toHaveTextContent(/\$\d+\.\d{2}\/(hr|mo)/);
    expect(container).not.toHaveTextContent('From provider');
  });

  it('renders nothing when pricing is absent', () => {
    const { container } = renderWithProviders(<CatalogItemPrice />);

    expect(container).toBeEmptyDOMElement();
  });
});
