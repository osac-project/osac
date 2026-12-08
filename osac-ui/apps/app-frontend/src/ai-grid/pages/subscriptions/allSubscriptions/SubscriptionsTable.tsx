// Ported from krisv/ai-grid-cloud-provider-poc src/app/pages/subscriptions/allSubscriptions/SubscriptionsTable.tsx at 62319b8.
// Adapted from opendatahub-io/odh-dashboard
// packages/maas/frontend/src/app/pages/subscriptions/allSubscriptions/SubscriptionsTable.tsx
// upstream commit: 8051fbbea117457b4da4074fb2856b732e6677a4
// The PoC's dashboard Table: sortable columns, the console's PaginatedTable, and its
// "No results found" view when the filter matches nothing. Each row is its own Tbody, so its
// groups or models can expand under it.
import { useMemo, useState } from 'react';
import { Skeleton } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { subscriptionsColumns } from './columns';
import type { ModelsState } from './ExpandedModelsPanel';
import type { OrganizationRef } from '../subscriptionText';
import { SubscriptionTableRow } from './SubscriptionTableRow';
import { PaginatedTable } from '../../../components/PaginatedTable';
import { TableEmptyRow } from '../../../components/TableEmptyRow';
import { TableSkeletonRows } from '../../../components/TableSkeletonRows';
import type { Subscription } from '../../../gen/ai_grid/v1/subscription_type_pb';
import type { ModelView } from '../../models/modelView';

type Props = {
  subscriptions: Subscription[];
  isLoading: boolean;
  /** A subscription's organization: its name, its id while unknown, or missing (organizationRefOf). */
  organizationOf: (subscription: Subscription) => OrganizationRef;
  /** The models, for the rows' models expansion, and whether they have loaded. */
  models: ModelView[];
  modelsState: ModelsState;
  toolbarContent: React.ReactNode;
  onClearFilters: () => void;
  canWrite: boolean;
  onDelete: (subscription: Subscription) => void;
};

export const SubscriptionsTable: React.FC<Props> = ({
  subscriptions,
  isLoading,
  organizationOf,
  models,
  modelsState,
  toolbarContent,
  onClearFilters,
  canWrite,
  onDelete,
}) => {
  const [sortBy, setSortBy] = useState<{ index: number; direction: 'asc' | 'desc' }>({
    index: 0,
    direction: 'asc',
  });
  const columns = useMemo(() => subscriptionsColumns(organizationOf), [organizationOf]);
  const sorted = useMemo(() => {
    const compare = columns[sortBy.index].sortable;
    return [...subscriptions].sort((a, b) => compare(a, b) * (sortBy.direction === 'asc' ? 1 : -1));
  }, [subscriptions, columns, sortBy]);

  return (
    <>
      <PaginatedTable
        rows={sorted}
        isLoading={isLoading}
        toolbar={toolbarContent}
        clearAllFilters={onClearFilters}
      >
        {(pageRows) => (
          <Table aria-label="Subscriptions" data-testid="subscriptions-table">
            <Thead>
              <Tr>
                {columns.map((col, index) => (
                  <Th
                    key={col.label}
                    width={col.width}
                    modifier="wrap"
                    sort={{
                      sortBy,
                      columnIndex: index,
                      onSort: (_e, i, direction) => setSortBy({ index: i, direction }),
                    }}
                  >
                    {col.label}
                  </Th>
                ))}
                {canWrite && <Th screenReaderText="Actions" />}
              </Tr>
            </Thead>
            {isLoading ? (
              <Tbody>
                <TableSkeletonRows>
                  {columns.map(({ label }) => (
                    <Td key={label} dataLabel={label}>
                      <Skeleton fontSize="md" width="75%" />
                    </Td>
                  ))}
                  {canWrite && (
                    <Td isActionCell>
                      <Skeleton shape="circle" width="1rem" />
                    </Td>
                  )}
                </TableSkeletonRows>
              </Tbody>
            ) : sorted.length ? (
              pageRows.map((subscription) => (
                <SubscriptionTableRow
                  key={subscription.id}
                  subscription={subscription}
                  columns={columns}
                  organization={organizationOf(subscription)}
                  models={models}
                  modelsState={modelsState}
                  canWrite={canWrite}
                  onDelete={onDelete}
                />
              ))
            ) : (
              <Tbody>
                <TableEmptyRow
                  colSpan={columns.length + (canWrite ? 1 : 0)}
                  body="Adjust your filters and try again."
                  onClear={onClearFilters}
                />
              </Tbody>
            )}
          </Table>
        )}
      </PaginatedTable>
    </>
  );
};
