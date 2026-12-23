import { Content, Flex, FlexItem, Label, Stack, StackItem } from '@patternfly/react-core';

import type { CatalogItemPricing } from '@osac/types';
import { CatalogPricingStatus } from '@osac/types';

import { useTranslation } from '../../hooks/useTranslation';
import { deriveRateAmounts, formatDerivedCurrencyAmount } from '../Billing/derivedRateAmounts';
import { Timestamp } from '../Primitives/Timestamp';

const DECIMAL_AMOUNT_PATTERN = /^([+-]?)(\d+)(?:\.(\d+))?$/;

const sumPerSecondAmounts = (amounts: readonly string[]): string | undefined => {
  if (amounts.length === 0) {
    return undefined;
  }

  const parsedAmounts: { sign: string; integer: string; fraction: string }[] = [];
  let scale = 0;
  for (const amount of amounts) {
    const match = DECIMAL_AMOUNT_PATTERN.exec(amount);
    if (!match) {
      return undefined;
    }

    const [, sign, integer, fraction = ''] = match;
    parsedAmounts.push({ sign, integer, fraction });
    scale = Math.max(scale, fraction.length);
  }

  const total = parsedAmounts.reduce((sum, { sign, integer, fraction }) => {
    const value = BigInt(`${integer}${fraction.padEnd(scale, '0')}`);
    return sum + (sign === '-' ? -value : value);
  }, 0n);
  const negative = total < 0n;
  const digits = (negative ? -total : total).toString().padStart(scale + 1, '0');
  const integer = scale === 0 ? digits : digits.slice(0, -scale);
  const fraction = scale === 0 ? '' : digits.slice(-scale).replace(/0+$/, '');

  return `${negative ? '-' : ''}${integer}${fraction ? `.${fraction}` : ''}`;
};

interface CatalogItemPriceProps {
  pricing?: CatalogItemPricing;
}

const CatalogItemPrice = ({ pricing }: CatalogItemPriceProps) => {
  const { t } = useTranslation();

  if (!pricing) {
    return null;
  }

  const isCurrent = pricing.status === CatalogPricingStatus.CURRENT;
  const isStale = pricing.status === CatalogPricingStatus.STALE;
  const isUnavailable = pricing.status === CatalogPricingStatus.UNAVAILABLE;
  const currencyCode = pricing.currencyCode ?? '';
  const summedRate =
    !isUnavailable &&
    (isCurrent || isStale) &&
    pricing.components.every((component) => component.unit === 'second')
      ? sumPerSecondAmounts(pricing.components.map((component) => component.amount))
      : undefined;
  const derivedRate = summedRate === undefined ? undefined : deriveRateAmounts(summedRate);
  const hasDerivedRate = derivedRate !== undefined;

  return (
    <Stack hasGutter>
      <StackItem>
        <Flex flexWrap={{ default: 'wrap' }} gap={{ default: 'gapXs' }}>
          <FlexItem>
            <Label>{t('Rate')}</Label>
          </FlexItem>
          {isStale ? (
            <FlexItem>
              <Label color="orange">{t('Stale price')}</Label>
            </FlexItem>
          ) : null}
          {pricing.priceMayVary ? (
            <FlexItem>
              <Label color="orange">{t('Price may vary')}</Label>
            </FlexItem>
          ) : null}
        </Flex>
      </StackItem>
      <StackItem>
        <Content component="small" className="pf-v6-u-color-text-subtle">
          {t('Provider-configured service rate')}
        </Content>
      </StackItem>
      {!derivedRate ? (
        <StackItem>
          <Content component="p">{t('Price unavailable')}</Content>
        </StackItem>
      ) : (
        <StackItem>
          <Content component="p" className="pf-v6-u-text-break-word">
            {t('{{hourly}}/hr · {{monthly}}/mo per instance', {
              hourly: formatDerivedCurrencyAmount(derivedRate.hourly, currencyCode),
              monthly: formatDerivedCurrencyAmount(derivedRate.monthly, currencyCode),
            })}
          </Content>
        </StackItem>
      )}
      {hasDerivedRate ? (
        <StackItem>
          <Content component="small" className="pf-v6-u-color-text-subtle">
            {t('OSAC-derived, 730-hour month')}
          </Content>
        </StackItem>
      ) : null}
      {isCurrent && hasDerivedRate ? (
        <StackItem>
          <Content component="small" className="pf-v6-u-color-text-subtle">
            {t('From provider')}
            {pricing.asOf ? (
              <>
                {' · '}
                <Timestamp value={pricing.asOf} format="Date" />
              </>
            ) : null}
          </Content>
        </StackItem>
      ) : isStale ? (
        <StackItem>
          <Content component="small" className="pf-v6-u-color-text-subtle">
            {t('Previously confirmed by provider')}
          </Content>
        </StackItem>
      ) : null}
    </Stack>
  );
};

export default CatalogItemPrice;
