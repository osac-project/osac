import { Content } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { CatalogPricingInput, ProviderRateCardItem } from '@osac/types/private';

import { deriveRateAmounts, formatCurrencyAmount } from './derivedRateAmounts';
import ProviderRateCatalogMatches from './ProviderRateCatalogMatches';
import ProviderRateConditions from './ProviderRateConditions';
import { useTranslation } from '../../hooks/useTranslation';

interface ProviderRateCardItemsTableProps {
  items: readonly ProviderRateCardItem[];
  catalogInputs: readonly CatalogPricingInput[];
}

const ProviderRateCardItemsTable = ({ items, catalogInputs }: ProviderRateCardItemsTableProps) => {
  const { t } = useTranslation();
  const columns = {
    resource: t('Resource'),
    condition: t('Condition'),
    currency: t('Currency'),
    rate: t('Rate per second'),
    hourly: t('Hourly'),
    monthly: t('Monthly'),
    catalogItems: t('Catalog items'),
  };

  return (
    <Table aria-label={t('Provider rates')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columns.resource}</Th>
          <Th>{columns.condition}</Th>
          <Th>{columns.currency}</Th>
          <Th>{columns.rate}</Th>
          <Th>{columns.hourly}</Th>
          <Th>{columns.monthly}</Th>
          <Th>{columns.catalogItems}</Th>
        </Tr>
      </Thead>
      <Tbody>
        {items.map((item, index) => {
          const amounts = deriveRateAmounts(item.rate?.amount ?? '');
          const derivedPeriods = ['hourly', 'monthly'] as const;
          return (
            <Tr key={`${item.service}:${item.dimension}:${item.currencyCode}:${index}`}>
              <Td dataLabel={columns.resource}>{item.dimension}</Td>
              <Td dataLabel={columns.condition}>
                <ProviderRateConditions conditions={item.resourceConditions} />
              </Td>
              <Td dataLabel={columns.currency}>{item.currencyCode || '—'}</Td>
              <Td dataLabel={columns.rate}>
                {item.rate ? formatCurrencyAmount(item.rate.amount, item.currencyCode) : '—'}
              </Td>
              {derivedPeriods.map((period) => (
                <Td key={period} dataLabel={columns[period]}>
                  {amounts ? (
                    <>
                      <div>{formatCurrencyAmount(amounts[period], item.currencyCode)}</div>
                      <Content component="small">{t('Derived by OSAC')}</Content>
                    </>
                  ) : (
                    '—'
                  )}
                </Td>
              ))}
              <Td dataLabel={columns.catalogItems}>
                <ProviderRateCatalogMatches item={item} catalogInputs={catalogInputs} />
              </Td>
            </Tr>
          );
        })}
      </Tbody>
    </Table>
  );
};

export default ProviderRateCardItemsTable;
