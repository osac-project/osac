import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
  Label,
  StackItem,
} from '@patternfly/react-core';

import type { CatalogItemPricing } from '@osac/types';
import { CatalogPricingStatus } from '@osac/types';

import { deriveCatalogItemRate, formatDerivedCurrencyAmount } from './catalogItemDerivedRates';
import type { CatalogItem } from './catalogItemDisplay';
import { useTranslation } from '../../hooks/useTranslation';

interface CatalogItemPriceProps {
  item?: CatalogItem;
  pricing?: CatalogItemPricing;
  asCardSection?: boolean;
}

const pricingFromItem = (item: CatalogItem): CatalogItemPricing | undefined => {
  switch (item.$typeName) {
    case 'osac.public.v1.ComputeInstanceCatalogItem':
    case 'osac.public.v1.ClusterCatalogItem':
      return item.pricing;
    default:
      return undefined;
  }
};

const CatalogItemPrice = ({ item, pricing: pricingProp, asCardSection }: CatalogItemPriceProps) => {
  const { t } = useTranslation();
  const pricing = pricingProp ?? (item ? pricingFromItem(item) : undefined);

  if (!pricing) {
    return null;
  }

  const isStale = pricing.status === CatalogPricingStatus.STALE;
  const currencyCode = pricing.currencyCode ?? '';
  const derivedRate = deriveCatalogItemRate(pricing);

  const row = (
    <DescriptionListGroup>
      <DescriptionListTerm>{t('Rate')}</DescriptionListTerm>
      <DescriptionListDescription>
        {!derivedRate ? (
          t('Rate unavailable')
        ) : (
          <Flex flexWrap={{ default: 'wrap' }} gap={{ default: 'gapXs' }}>
            <FlexItem>
              {t('{{hourly}}/hr · {{monthly}}/mo per instance', {
                hourly: formatDerivedCurrencyAmount(derivedRate.hourly, currencyCode),
                monthly: formatDerivedCurrencyAmount(derivedRate.monthly, currencyCode),
              })}
            </FlexItem>
            {isStale ? (
              <FlexItem>
                <Label color="orange" isCompact>
                  {t('Stale price')}
                </Label>
              </FlexItem>
            ) : null}
            {pricing.priceMayVary ? (
              <FlexItem>
                <Label color="orange" isCompact>
                  {t('Price may vary')}
                </Label>
              </FlexItem>
            ) : null}
          </Flex>
        )}
      </DescriptionListDescription>
    </DescriptionListGroup>
  );

  if (asCardSection) {
    return (
      <StackItem>
        <DescriptionList isCompact>{row}</DescriptionList>
      </StackItem>
    );
  }

  return row;
};

export default CatalogItemPrice;
