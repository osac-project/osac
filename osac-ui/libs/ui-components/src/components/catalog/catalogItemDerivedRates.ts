import type { CatalogItemPricing } from '@osac/types';
import { CatalogPricingStatus } from '@osac/types';

const RATE_DECIMAL_PATTERN = /^([+-]?)(\d+)(?:\.(\d+))?$/;

const DISPLAY_LOCALE = 'en-US';

const HOURLY_DECIMALS = 2;
const MONTHLY_DECIMALS = 0;

interface Rational {
  numerator: bigint;
  denominator: bigint;
}

interface DerivedRateAmounts {
  hourly: string;
  monthly: string;
}

const parseRate = (amount: string): Rational | undefined => {
  const match = RATE_DECIMAL_PATTERN.exec(amount);
  if (!match) {
    return undefined;
  }

  const [, sign, integer, fraction = ''] = match;
  const digits = BigInt(`${integer}${fraction}`);
  return {
    numerator: sign === '-' ? -digits : digits,
    denominator: 10n ** BigInt(fraction.length),
  };
};

const roundToScale = ({ numerator, denominator }: Rational, decimals: number): string => {
  const negative = numerator < 0n;
  const absolute = negative ? -numerator : numerator;
  const scale = 10n ** BigInt(decimals);
  const scaled = absolute * scale;
  let units = scaled / denominator;
  if ((scaled % denominator) * 2n >= denominator) {
    units += 1n;
  }
  if (units === 0n) {
    return decimals === 0 ? '0' : '0.00';
  }

  const sign = negative ? '-' : '';
  const whole = units / scale;
  const fraction = decimals === 0 ? '' : `.${(units % scale).toString().padStart(decimals, '0')}`;
  return `${sign}${whole}${fraction}`;
};

const deriveRateAmounts = (amount: string): DerivedRateAmounts | undefined => {
  const parsed = parseRate(amount);
  if (!parsed) {
    return undefined;
  }

  const hourly = { numerator: parsed.numerator * 3600n, denominator: parsed.denominator };
  const monthly = { numerator: hourly.numerator * 730n, denominator: parsed.denominator };
  return {
    hourly: roundToScale(hourly, HOURLY_DECIMALS),
    monthly: roundToScale(monthly, MONTHLY_DECIMALS),
  };
};

const sumPerSecondAmounts = (amounts: readonly string[]): string | undefined => {
  if (amounts.length === 0) {
    return undefined;
  }

  const parsedAmounts: Rational[] = [];
  let scale = 0;
  for (const amount of amounts) {
    const parsed = parseRate(amount);
    if (!parsed) {
      return undefined;
    }

    parsedAmounts.push(parsed);
    scale = Math.max(scale, parsed.denominator.toString().length - 1);
  }

  const common = 10n ** BigInt(scale);
  const total = parsedAmounts.reduce(
    (sum, { numerator, denominator }) => sum + numerator * (common / denominator),
    0n,
  );
  const negative = total < 0n;
  const digits = (negative ? -total : total).toString().padStart(scale + 1, '0');
  const integer = scale === 0 ? digits : digits.slice(0, -scale);
  const fraction = scale === 0 ? '' : digits.slice(-scale).replace(/0+$/, '');

  return `${negative ? '-' : ''}${integer}${fraction ? `.${fraction}` : ''}`;
};

// Fulfillment sends component amounts per second; this sums them and derives
// hourly (×3600) and monthly (×730) strings for display.
export const deriveCatalogItemRate = (
  pricing: CatalogItemPricing,
): DerivedRateAmounts | undefined => {
  if (pricing.status === CatalogPricingStatus.UNAVAILABLE) {
    return undefined;
  }
  if (
    pricing.status !== CatalogPricingStatus.CURRENT &&
    pricing.status !== CatalogPricingStatus.STALE
  ) {
    return undefined;
  }
  if (!pricing.components.every((component) => component.unit === 'second')) {
    return undefined;
  }

  const summed = sumPerSecondAmounts(pricing.components.map((component) => component.amount));
  return summed === undefined ? undefined : deriveRateAmounts(summed);
};

const CURRENCY_AMOUNT_PATTERN = /^([+-]?\d+)(?:\.(\d{1,2}))?$/;

export const formatEstimateAmounts = (
  hourlyAmount: string,
  monthlyAmount: string,
  currencyCode: string,
): { hourly: string; monthly: string } | undefined => {
  const hourly = parseRate(hourlyAmount);
  const monthly = parseRate(monthlyAmount);
  if (!hourly || !monthly) {
    return undefined;
  }
  return {
    hourly: formatDerivedCurrencyAmount(roundToScale(hourly, HOURLY_DECIMALS), currencyCode),
    monthly: formatDerivedCurrencyAmount(roundToScale(monthly, MONTHLY_DECIMALS), currencyCode),
  };
};

export const formatDerivedCurrencyAmount = (amount: string, currencyCode: string): string => {
  const fallback = currencyCode.trim() === '' ? amount : `${amount} ${currencyCode}`;
  const match = CURRENCY_AMOUNT_PATTERN.exec(amount);
  if (!match) {
    return fallback;
  }

  const [, whole, fraction = ''] = match;
  try {
    const formatter = new Intl.NumberFormat(DISPLAY_LOCALE, {
      style: 'currency',
      currency: currencyCode,
      currencyDisplay: 'symbol',
      minimumFractionDigits: fraction.length,
      maximumFractionDigits: 2,
    });
    const localizedFraction = new Intl.NumberFormat(DISPLAY_LOCALE, {
      useGrouping: false,
      minimumIntegerDigits: 2,
      maximumFractionDigits: 0,
    }).format(BigInt(fraction === '' ? '0' : fraction));
    const wholeValue = whole === '-0' ? -0 : BigInt(whole);
    return formatter
      .formatToParts(wholeValue)
      .map((part) => (part.type === 'fraction' ? localizedFraction : part.value))
      .join('');
  } catch (error) {
    if (error instanceof RangeError) {
      return fallback;
    }
    throw error;
  }
};
