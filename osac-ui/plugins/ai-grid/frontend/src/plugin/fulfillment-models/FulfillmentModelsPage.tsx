import { SearchInput, Skeleton, ToolbarItem } from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import { useState } from 'react';
import { Link } from 'react-router-dom';
import { PaginatedTable } from '../../components/PaginatedTable';
import { RefreshButton } from '../../components/RefreshButton';
import { RelativeTime } from '../../components/RelativeTime';
import { TableEmptyRow } from '../../components/TableEmptyRow';
import { TableSkeletonRows } from '../../components/TableSkeletonRows';
import { EmptyListState } from '../../components/states/EmptyListState';
import { PageStateSection } from '../../components/states/PageStateSection';
import { useCatalogPages } from '../../pages/catalogPages';
import { EMPTY_VALUE } from '../../utilities/format';
import { creationTime, phaseLabel, useFulfillmentModels } from './useFulfillmentModels';

const columns = ['Name', 'Base configurations', 'Clusters', 'Created', 'Status'];

export const FulfillmentModelsPage = () => {
  const { data: models, loaded, error, isFetching, refresh } = useFulfillmentModels();
  const { modelViewPath } = useCatalogPages();
  const [filter, setFilter] = useState('');
  const rows = models.filter((model) => model.id.toLowerCase().includes(filter.trim().toLowerCase()));

  return (
    <PageStateSection
      title="Models"
      description="Read-only catalog from OSAC Fulfillment."
      loaded={loaded}
      error={error}
      onRetry={() => void refresh()}
      subject="Models"
      loadingLabel="Loading models"
      showWhileLoading
    >
      {loaded && models.length === 0 ? (
        <EmptyListState title="No models" icon={CubesIcon}>
          The Fulfillment catalog has no models.
        </EmptyListState>
      ) : (
        <PaginatedTable
          rows={rows}
          isLoading={!loaded}
          toolbar={
            <>
              <ToolbarItem>
                <SearchInput
                  aria-label="Filter by model name"
                  value={filter}
                  onChange={(_event, value) => setFilter(value)}
                  onClear={() => setFilter('')}
                />
              </ToolbarItem>
              <ToolbarItem>
                <RefreshButton onRefresh={() => void refresh()} isRefreshing={isFetching} />
              </ToolbarItem>
            </>
          }
        >
          {(pageRows) => (
            <Table aria-label="Models">
              <Thead>
                <Tr>
                  {columns.map((column) => (
                    <Th key={column}>{column}</Th>
                  ))}
                </Tr>
              </Thead>
              <Tbody>
                {!loaded ? (
                  <TableSkeletonRows>
                    {columns.map((column) => (
                      <Td key={column} dataLabel={column}>
                        <Skeleton fontSize="md" width="75%" />
                      </Td>
                    ))}
                  </TableSkeletonRows>
                ) : pageRows.length === 0 ? (
                  <TableEmptyRow
                    colSpan={columns.length}
                    body="Change the filter to see more models."
                    onClear={() => setFilter('')}
                  />
                ) : (
                  pageRows.map((model) => (
                    <Tr key={model.id}>
                      <Td dataLabel="Name">
                        <Link to={modelViewPath(model.id)}>{model.id}</Link>
                      </Td>
                      <Td dataLabel="Base configurations">{model.spec?.baseRefs.join(', ') || EMPTY_VALUE}</Td>
                      <Td dataLabel="Clusters">
                        {model.status?.placement?.selectedClusters.join(', ') || EMPTY_VALUE}
                      </Td>
                      <Td dataLabel="Created">
                        <RelativeTime time={creationTime(model)} />
                      </Td>
                      <Td dataLabel="Status">{phaseLabel(model)}</Td>
                    </Tr>
                  ))
                )}
              </Tbody>
            </Table>
          )}
        </PaginatedTable>
      )}
    </PageStateSection>
  );
};
