import { describe, expect, it } from 'vitest';

import { deriveRateAmounts, formatDerivedCurrencyAmount } from './derivedRateAmounts';

describe('deriveRateAmounts', () => {
  it('derives hourly and fixed 730-hour monthly values with exact decimal arithmetic', () => {
    expect(deriveRateAmounts('0.001')).toEqual({ hourly: '3.60', monthly: '2628.00' });
  });

  it('rounds half-up at the half-cent boundary and canonicalizes rounded negative zero', () => {
    expect(deriveRateAmounts('0.0000013888888888888889')).toEqual({
      hourly: '0.01',
      monthly: '3.65',
    });
    expect(deriveRateAmounts('0.0000013888888888888888')).toEqual({
      hourly: '0.00',
      monthly: '3.65',
    });
    expect(deriveRateAmounts('-0.00000000001')).toEqual({ hourly: '0.00', monthly: '0.00' });
  });

  it('keeps tiny values and very long decimal strings exact without exponent notation', () => {
    expect(deriveRateAmounts('0.0000000000000000000000000000001')).toEqual({
      hourly: '0.00',
      monthly: '0.00',
    });
    const long = deriveRateAmounts('12345678901234567890.12345678901234567890');
    expect(long?.hourly).toBe('44444444044444444404444.44');
    expect(long?.monthly).not.toMatch(/[eE]/);
  });

  it.each(['', '1e-3', 'NaN', '1.2.3', ' 1.00', '+.5'])(
    'rejects invalid decimal syntax %j',
    (amount) => {
      expect(deriveRateAmounts(amount)).toBeUndefined();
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
  });

  it('preserves non-derived amounts and omits blank currency codes', () => {
    expect(formatDerivedCurrencyAmount('5', 'USD')).toBe('5 USD');
    expect(formatDerivedCurrencyAmount('3.60', '  ')).toBe('3.60');
  });
});
