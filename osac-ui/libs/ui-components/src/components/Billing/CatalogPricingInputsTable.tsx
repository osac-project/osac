import { Link } from 'react-router-dom';
import { EmptyState, EmptyStateBody } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { CatalogPricingInput } from '@osac/types/private';

import { useTranslation } from '../../hooks/useTranslation';

interface CatalogPricingInputsTableProps {
  inputs: readonly CatalogPricingInput[];
}

const catalogItemPath = (service: string, id: string): string | undefined => {
  if (service === 'compute_instance') {
    return `/catalog/vms/${id}`;
  }
  if (service === 'cluster') {
    return `/catalog/clusters/${id}`;
  }
  return undefined;
};

const CatalogPricingInputsTable = ({ inputs }: CatalogPricingInputsTableProps) => {
  const { t } = useTranslation();

  if (inputs.length === 0) {
    return (
      <EmptyState titleText={t('No catalog pricing inputs found')} headingLevel="h2">
        <EmptyStateBody>
          {t('No catalog items currently use or offer billable values.')}
        </EmptyStateBody>
      </EmptyState>
    );
  }

  const columns = {
    service: t('Service'),
    dimension: t('Dimension'),
    value: t('Value'),
    catalogItems: t('Catalog items'),
  };

  return (
    <Table aria-label={t('Catalog pricing inputs')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columns.service}</Th>
          <Th>{columns.dimension}</Th>
          <Th>{columns.value}</Th>
          <Th>{columns.catalogItems}</Th>
        </Tr>
      </Thead>
      <Tbody>
        {inputs.map((input) => (
          <Tr key={`${input.service}:${input.dimension}:${input.value}`}>
            <Td dataLabel={columns.service}>{input.service}</Td>
            <Td dataLabel={columns.dimension}>{input.dimension}</Td>
            <Td dataLabel={columns.value}>
              {input.value || (input.acceptsAnyValue ? t('Any value') : '—')}
              {input.acceptsAnyValue && <div>{t('Accepts any value')}</div>}
            </Td>
            <Td dataLabel={columns.catalogItems}>
              {input.catalogItems.length === 0 ? (
                t('No catalog items')
              ) : (
                <ul>
                  {input.catalogItems.map((item) => {
                    const name = item.title || item.name;
                    const path = catalogItemPath(input.service, item.id);
                    return <li key={item.id}>{path ? <Link to={path}>{name}</Link> : name}</li>;
                  })}
                </ul>
              )}
            </Td>
          </Tr>
        ))}
      </Tbody>
    </Table>
  );
};

export default CatalogPricingInputsTable;
