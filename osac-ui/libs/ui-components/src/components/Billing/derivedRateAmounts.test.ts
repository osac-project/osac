import { describe, expect, it } from 'vitest';

import { deriveRateAmounts, formatCurrencyAmount } from './derivedRateAmounts';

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

describe('formatCurrencyAmount', () => {
  it.each(['USD', 'INR', 'ZAR', 'AUD'])(
    'formats %s with its currency sign and two decimals',
    (currency) => {
      const formatted = formatCurrencyAmount('3.60', currency);
      const currencyPart = new Intl.NumberFormat(undefined, {
        style: 'currency',
        currency,
        currencyDisplay: 'symbol',
        minimumFractionDigits: 2,
        maximumFractionDigits: 2,
      })
        .formatToParts(0)
        .find((part) => part.type === 'currency')?.value;

      expect(formatted).toContain(currencyPart);
      expect(formatted).toContain('3.60');
    },
  );

  it('keeps every fraction digit of per-second amounts with the currency sign', () => {
    expect(formatCurrencyAmount('0.0000123', 'USD')).toBe('$0.0000123');
    expect(formatCurrencyAmount('-0.0000123', 'USD')).toBe('-$0.0000123');
    expect(formatCurrencyAmount('5', 'USD')).toBe('$5.00');
  });

  it('falls back to amount and code for an invalid ISO code without throwing', () => {
    expect(formatCurrencyAmount('3.60', 'XYZ9')).toBe('3.60 XYZ9');
  });

  it('preserves unparseable amounts and omits blank currency codes', () => {
    expect(formatCurrencyAmount('1e-3', 'USD')).toBe('1e-3 USD');
    expect(formatCurrencyAmount('3.60', '  ')).toBe('3.60');
  });
});
