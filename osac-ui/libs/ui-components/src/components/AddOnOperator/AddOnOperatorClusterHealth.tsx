import { EmptyState, Pagination, Stack, StackItem } from '@patternfly/react-core';
import { Table, Th, Thead, Tr } from '@patternfly/react-table';

import { Clusters } from '@osac/types';
import type { AddOnOperator } from '@osac/types/private';
import { useClusterPage } from '@osac/ui-components/components/Cluster/cluster';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import QueryErrorState from '@osac/ui-components/components/Resource/QueryErrorState';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorClusterHealthRow from './AddOnOperatorClusterHealthRow';
import AddOnOperatorFleetSummary from './AddOnOperatorFleetSummary';
import { operatorFleetFilter } from './operatorFleetFilter';

interface AddOnOperatorClusterHealthProps {
  operator: AddOnOperator;
}

const AddOnOperatorClusterHealth = ({ operator }: AddOnOperatorClusterHealthProps) => {
  const { t } = useTranslation();
  const permission = usePermissions(Clusters, 'list');
  const result = useClusterPage(operatorFleetFilter(operator), permission.allowed);
  const error = permission.error ?? result.error;
  const clusters = result.data?.items ?? [];

  if (error) {
    return (
      <div role="alert">
        <QueryErrorState
          error={error}
          title={t('Could not load cluster health')}
          onRetry={permission.allowed ? () => void result.refetch() : undefined}
        />
      </div>
    );
  }

  if (!permission.isLoading && !permission.allowed) {
    return (
      <div role="alert">
        <UnauthorizedErrorState />
      </div>
    );
  }

  return (
    <Stack hasGutter>
      {permission.allowed && result.total > 0 && (
        <StackItem>
          <AddOnOperatorFleetSummary operator={operator} clusterTotal={result.total} />
        </StackItem>
      )}
      <StackItem>
        <ListPageBody mode="inline" isLoading={permission.isLoading || result.loading}>
          {clusters.length === 0 ? (
            <EmptyState titleText={t('No clusters use this operator')} headingLevel="h2" />
          ) : (
            <Table
              role="table"
              aria-label={t('Clusters using {{operator}}', {
                operator: operator.title || operator.id,
              })}
              variant="compact"
              isExpandable
            >
              <Thead>
                <Tr>
                  <Th aria-label={t('Failure details')} />
                  <Th>{t('Cluster')}</Th>
                  <Th>{t('Tenant')}</Th>
                  <Th>{t('Catalog item')}</Th>
                  <Th>{t('Status')}</Th>
                  <Th>{t('Last update')}</Th>
                </Tr>
              </Thead>
              {clusters.map((cluster) => (
                <AddOnOperatorClusterHealthRow
                  key={cluster.id}
                  cluster={cluster}
                  operator={operator}
                />
              ))}
            </Table>
          )}
        </ListPageBody>
      </StackItem>
      {result.total > 0 && (
        <StackItem>
          <Pagination
            itemCount={result.total}
            perPage={result.perPage}
            perPageOptions={[]}
            page={result.page}
            onSetPage={(_event, page) => result.setPage(page)}
          />
        </StackItem>
      )}
    </Stack>
  );
};

export default AddOnOperatorClusterHealth;
