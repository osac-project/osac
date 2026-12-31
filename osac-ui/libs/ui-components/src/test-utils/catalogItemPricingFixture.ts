import { create } from '@bufbuild/protobuf';

import {
  type CatalogItemPricing,
  CatalogItemPricingSchema,
  type CatalogPriceComponent,
  CatalogPriceComponentSchema,
  CatalogPricingStatus,
} from '@osac/types';

export const makeComponent = (
  amount: string,
  unit = 'second',
  overrides: Partial<
    Pick<CatalogPriceComponent, 'id' | 'attribute' | 'amount' | 'unit' | 'description'>
  > = {},
) =>
  create(CatalogPriceComponentSchema, {
    id: 'private-rate-component-id',
    attribute: 'compute',
    amount,
    unit,
    description: 'Compute',
    ...overrides,
  });

export const makePricing = (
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
