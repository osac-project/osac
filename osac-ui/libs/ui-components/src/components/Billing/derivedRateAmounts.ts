const RATE_DECIMAL_PATTERN = /^([+-]?)(\d+)(?:\.(\d+))?$/;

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

const roundToCents = ({ numerator, denominator }: Rational): string => {
  const negative = numerator < 0n;
  const absolute = negative ? -numerator : numerator;
  const scaled = absolute * 100n;
  let cents = scaled / denominator;
  if ((scaled % denominator) * 2n >= denominator) {
    cents += 1n;
  }
  if (cents === 0n) {
    return '0.00';
  }

  const sign = negative ? '-' : '';
  return `${sign}${cents / 100n}.${(cents % 100n).toString().padStart(2, '0')}`;
};

export const deriveRateAmounts = (amount: string): DerivedRateAmounts | undefined => {
  const parsed = parseRate(amount);
  if (!parsed) {
    return undefined;
  }

  const hourly = { numerator: parsed.numerator * 3600n, denominator: parsed.denominator };
  const monthly = { numerator: hourly.numerator * 730n, denominator: parsed.denominator };
  return { hourly: roundToCents(hourly), monthly: roundToCents(monthly) };
};

export const formatCurrencyAmount = (amount: string, currencyCode: string): string => {
  const fallback = currencyCode.trim() === '' ? amount : `${amount} ${currencyCode}`;
  const decimal = RATE_DECIMAL_PATTERN.exec(amount);
  if (!decimal) {
    return fallback;
  }

  const [, sign, whole, fraction = ''] = decimal;
  const fractionDigits = Math.max(2, fraction.length);
  try {
    const formatter = new Intl.NumberFormat(undefined, {
      style: 'currency',
      currency: currencyCode,
      currencyDisplay: 'symbol',
      minimumFractionDigits: fractionDigits,
      maximumFractionDigits: fractionDigits,
    });
    const digits = new Intl.NumberFormat(undefined, { useGrouping: false });
    const localizedFraction = fraction
      .padEnd(fractionDigits, '0')
      .replace(/\d/g, (digit) => digits.format(Number(digit)));
    const absolute = BigInt(whole);
    const value = sign === '-' ? (absolute === 0n ? -0 : -absolute) : absolute;
    return formatter
      .formatToParts(value)
      .map((part) => (part.type === 'fraction' ? localizedFraction : part.value))
      .join('');
  } catch (error) {
    if (error instanceof RangeError) {
      return fallback;
    }
    throw error;
  }
};
