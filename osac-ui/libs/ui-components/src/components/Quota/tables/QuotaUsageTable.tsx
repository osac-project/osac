import { EmptyState, EmptyStateBody } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaDimensionName from '../shared/QuotaDimensionName';
import QuotaStatusLabel from '../shared/QuotaStatusLabel';
import QuotaUsageCell from '../shared/QuotaUsageCell';
import type { QuotaUsageRow } from '../utils/quotaDimensions';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  isQuotaDimensionEnabled,
  quotaDomainLabel,
} from '../utils/quotaDimensions';

interface QuotaUsageTableProps {
  dimensions: readonly QuotaUsageRow[];
  ariaLabel: string;
  emptyMessage?: string;
  emptyHeadingLevel?: 'h2' | 'h3';
}

/**
 * The read-only quota table for one scope. Every quota view renders a table,
 * so usage is never shown as rings in one place and a table in another.
 */
const QuotaUsageTable = ({
  dimensions,
  ariaLabel,
  emptyMessage,
  emptyHeadingLevel = 'h2',
}: QuotaUsageTableProps) => {
  const { t } = useTranslation();
  const { enabledServices } = useSession();
  const visible = dimensions.filter((dimension) =>
    isQuotaDimensionEnabled(dimension.dimension, enabledServices),
  );
  const byId = new Map(visible.map((dimension) => [dimension.dimension, dimension]));
  const visibleDimensions = describeQuotaDimensions(byId.keys())
    .map((info) => byId.get(info.id))
    .filter((dimension): dimension is QuotaUsageRow => dimension !== undefined);

  if (visibleDimensions.length === 0) {
    return (
      <EmptyState titleText={t('No quota dimensions found')} headingLevel={emptyHeadingLevel}>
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
