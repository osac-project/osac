import { describe, expect, it } from 'vitest';

import { CatalogPricingStatus } from '@osac/types';

import { deriveCatalogItemRate, formatDerivedCurrencyAmount } from './catalogItemDerivedRates';
import { makeComponent, makePricing } from '../../test-utils/catalogItemPricingFixture';

describe('deriveCatalogItemRate', () => {
  it('derives hourly amounts at cents and 730-hour monthly amounts at whole units', () => {
    const pricing = makePricing(CatalogPricingStatus.CURRENT, {
      components: [makeComponent('0.001')],
    });

    expect(deriveCatalogItemRate(pricing)).toEqual({ hourly: '3.60', monthly: '2628' });
  });

  it('rounds half-up at the target scale and canonicalizes rounded negative zero', () => {
    expect(
      deriveCatalogItemRate(
        makePricing(CatalogPricingStatus.CURRENT, {
          components: [makeComponent('0.0000013888888888888889')],
        }),
      ),
    ).toEqual({
      hourly: '0.01',
      monthly: '4',
    });
    expect(
      deriveCatalogItemRate(
        makePricing(CatalogPricingStatus.CURRENT, {
          components: [makeComponent('0.0000013888888888888888')],
        }),
      ),
    ).toEqual({
      hourly: '0.00',
      monthly: '4',
    });
    expect(
      deriveCatalogItemRate(
        makePricing(CatalogPricingStatus.CURRENT, {
          components: [makeComponent('-0.00000000001')],
        }),
      ),
    ).toEqual({ hourly: '0.00', monthly: '0' });
  });

  it('keeps tiny values and very long decimal strings exact without exponent notation', () => {
    expect(
      deriveCatalogItemRate(
        makePricing(CatalogPricingStatus.CURRENT, {
          components: [makeComponent('0.0000000000000000000000000000001')],
        }),
      ),
    ).toEqual({
      hourly: '0.00',
      monthly: '0',
    });
    const long = deriveCatalogItemRate(
      makePricing(CatalogPricingStatus.CURRENT, {
        components: [makeComponent('12345678901234567890.12345678901234567890')],
      }),
    );
    expect(long?.hourly).toBe('44444444044444444404444.44');
    expect(long?.monthly).toMatch(/^\d+$/);
  });

  it.each(['', '1e-3', 'NaN', '1.2.3', ' 1.00', '+.5'])(
    'rejects invalid decimal syntax %j',
    (amount) => {
      const pricing = makePricing(CatalogPricingStatus.CURRENT, {
        components: [makeComponent(amount)],
      });

      expect(deriveCatalogItemRate(pricing)).toBeUndefined();
    },
  );
});

describe('formatDerivedCurrencyAmount', () => {
  it.each([
    ['USD', '$3.60'],
    ['INR', '₹3.60'],
    ['ZAR', 'ZAR\u00a03.60'],
    ['AUD', 'A$3.60'],
  ])('formats %s with its currency sign and two decimals', (currency, expected) => {
    expect(formatDerivedCurrencyAmount('3.60', currency)).toBe(expected);
  });

  it('formats whole-unit amounts without forced decimals', () => {
    expect(formatDerivedCurrencyAmount('2628', 'USD')).toBe('$2,628');
    expect(formatDerivedCurrencyAmount('5', 'USD')).toBe('$5');
  });

  it('preserves the sign of negative amounts below one currency unit', () => {
    expect(formatDerivedCurrencyAmount('-0.36', 'USD')).toBe('-$0.36');
    expect(formatDerivedCurrencyAmount('-3.60', 'USD')).toBe('-$3.60');
  });

  it('formats independently of the host locale', () => {
    const originalNumberFormat = Intl.NumberFormat;
    Intl.NumberFormat = function (
      locales?: Intl.LocalesArgument,
      options?: Intl.NumberFormatOptions,
    ) {
      return new originalNumberFormat(locales ?? 'he-IL', options);
    } as unknown as typeof Intl.NumberFormat;

    try {
      expect(formatDerivedCurrencyAmount('3.60', 'USD')).toBe('$3.60');
    } finally {
      Intl.NumberFormat = originalNumberFormat;
    }
  });

  it('falls back to amount and code for an invalid ISO code without throwing', () => {
    expect(formatDerivedCurrencyAmount('3.60', 'XYZ9')).toBe('3.60 XYZ9');
    expect(formatDerivedCurrencyAmount('2628', 'XYZ9')).toBe('2628 XYZ9');
  });

  it('omits blank currency codes', () => {
    expect(formatDerivedCurrencyAmount('3.60', '  ')).toBe('3.60');
    expect(formatDerivedCurrencyAmount('2628', '')).toBe('2628');
  });
});
