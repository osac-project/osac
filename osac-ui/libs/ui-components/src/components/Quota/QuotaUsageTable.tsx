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
  quotaDomainLabel,
} from './quotaDimensions';
import QuotaStatusLabel from './QuotaStatusLabel';
import QuotaUsageCell from './QuotaUsageCell';

interface QuotaUsageRow {
  dimension: string;
  limit: bigint;
  usage: bigint;
}

interface QuotaUsageTableProps {
  dimensions: readonly QuotaUsageRow[];
  ariaLabel: string;
  emptyMessage?: string;
}

/**
 * The read-only quota table for one scope. Every quota view renders a table,
 * so usage is never shown as rings in one place and a table in another.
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
          <Th>{t('Service')}</Th>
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
                <QuotaDimensionName dimension={dimension.dimension} secondary="id" />
              </Td>
              <Td dataLabel={t('Service')}>{quotaDomainLabel(t, info.domain)}</Td>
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
