import { EmptyState, EmptyStateBody } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { QuotaUsageDimension } from '@osac/types';
import { useEnabledQuotaServices } from '@osac/ui-components/api/v1/quota';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaDimensionName from './QuotaDimensionName';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  isQuotaDimensionEnabled,
} from './quotaDimensions';
import QuotaStatusLabel from './QuotaStatusLabel';
import QuotaUsageCell from './QuotaUsageCell';

interface QuotaUsageTableProps {
  dimensions: readonly QuotaUsageDimension[];
  ariaLabel: string;
  emptyMessage?: string;
}

/**
 * The one read-only quota table: the tenant ceiling and every project view
 * use it, so usage is never shown as rings in one place and a table in another.
 */
const QuotaUsageTable = ({ dimensions, ariaLabel, emptyMessage }: QuotaUsageTableProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const visible = dimensions.filter((dimension) =>
    isQuotaDimensionEnabled(dimension.dimension, enabledServices),
  );
  const byId = new Map(visible.map((dimension) => [dimension.dimension, dimension]));
  const visibleDimensions = describeQuotaDimensions(byId.keys())
    .map((info) => byId.get(info.id))
    .filter((dimension): dimension is QuotaUsageDimension => dimension !== undefined);

  if (visibleDimensions.length === 0) {
    return (
      <EmptyState titleText={t('No quota dimensions found')} headingLevel="h2">
        <EmptyStateBody>
          {emptyMessage ?? t('No quota dimensions are reported for this scope.')}
        </EmptyStateBody>
      </EmptyState>
    );
  }

  return (
    <Table aria-label={ariaLabel} variant="compact" borders>
      <Thead>
        <Tr>
          <Th>{t('Dimension')}</Th>
          <Th>{t('Usage')}</Th>
          <Th>{t('Status')}</Th>
        </Tr>
      </Thead>
      <Tbody>
        {visibleDimensions.map((dimension) => {
          const info = describeQuotaDimension(dimension.dimension);
          return (
            <Tr key={dimension.dimension}>
              <Td dataLabel={t('Dimension')}>
                <QuotaDimensionName dimension={dimension.dimension} />
              </Td>
              <Td dataLabel={t('Usage')}>
                <QuotaUsageCell
                  usage={dimension.usage}
                  limit={dimension.limit}
                  unit={info.unit}
                  label={info.label}
                />
              </Td>
              <Td dataLabel={t('Status')}>
                <QuotaStatusLabel usage={dimension.usage} limit={dimension.limit} />
              </Td>
            </Tr>
          );
        })}
      </Tbody>
    </Table>
  );
};

export default QuotaUsageTable;
