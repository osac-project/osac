import { Button, Content, Flex, FlexItem, Spinner } from '@patternfly/react-core';

import { AddOnOperatorInstallState, Clusters } from '@osac/types';
import type { AddOnOperator } from '@osac/types/private';
import { useClusters } from '@osac/ui-components/components/Cluster/cluster';
import AddOnOperatorInstallStatusLabel from '@osac/ui-components/components/Cluster/AddOnOperatorInstallStatusLabel';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { operatorFleetFilter } from './operatorFleetFilter';

interface AddOnOperatorFleetSummaryProps {
  operator: AddOnOperator;
  poll?: boolean;
}

const AddOnOperatorFleetSummary = ({ operator, poll = false }: AddOnOperatorFleetSummaryProps) => {
  const { t } = useTranslation();
  const permission = usePermissions(Clusters, 'list');
  const refetchInterval = poll ? undefined : false;
  const request = { limit: 0 };
  const fleet = useClusters(
    { ...request, filter: operatorFleetFilter(operator) },
    permission.allowed,
    refetchInterval,
  );
  const total = fleet.data?.total;
  const hasStatusName = Boolean(operator.metadata?.name);
  const enabled = permission.allowed && Boolean(total) && hasStatusName;
  const installed = useClusters(
    { ...request, filter: operatorFleetFilter(operator, AddOnOperatorInstallState.INSTALLED) },
    enabled,
    refetchInterval,
  );
  const failed = useClusters(
    { ...request, filter: operatorFleetFilter(operator, AddOnOperatorInstallState.FAILED) },
    enabled,
    refetchInterval,
  );
  const installing = useClusters(
    { ...request, filter: operatorFleetFilter(operator, AddOnOperatorInstallState.INSTALLING) },
    enabled,
    refetchInterval,
  );
  const pending = useClusters(
    { ...request, filter: operatorFleetFilter(operator, AddOnOperatorInstallState.PENDING) },
    enabled,
    refetchInterval,
  );
  const counts = [
    { state: AddOnOperatorInstallState.INSTALLED, query: installed },
    { state: AddOnOperatorInstallState.FAILED, query: failed },
    { state: AddOnOperatorInstallState.INSTALLING, query: installing },
    { state: AddOnOperatorInstallState.PENDING, query: pending },
  ];
  const failedQueries = [fleet, ...(enabled ? counts.map(({ query }) => query) : [])].filter(
    (query) => query.isError,
  );

  if (
    permission.isLoading ||
    fleet.isLoading ||
    fleet.isPlaceholderData ||
    (enabled && counts.some(({ query }) => query.isLoading))
  ) {
    return <Spinner size="sm" aria-label={t('Loading fleet summary…')} />;
  }

  if (!permission.allowed || failedQueries.length > 0) {
    return (
      <Content component="p" role="alert">
        {t('Fleet summary unavailable.')}
        {permission.allowed && (
          <>
            {' '}
            <Button
              variant="link"
              isInline
              onClick={() => {
                for (const query of failedQueries) {
                  void query.refetch();
                }
              }}
            >
              {t('Retry')}
            </Button>
          </>
        )}
      </Content>
    );
  }

  if (total === 0) {
    return (
      <Content component="p">
        {t('Fleet')}: {t('No clusters yet')}
      </Content>
    );
  }

  return (
    <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
      <FlexItem>
        {t('Fleet')}:{' '}
        {total === 1 ? t('1 cluster') : t('{{clusterCount}} clusters', { clusterCount: total })}
      </FlexItem>
      {enabled &&
        counts.map(({ state, query }) => {
          const count = query.data?.total;
          return count === undefined || query.isPlaceholderData || count === 0 ? null : (
            <FlexItem key={state}>
              <AddOnOperatorInstallStatusLabel state={state} count={count} />
            </FlexItem>
          );
        })}
    </Flex>
  );
};

export default AddOnOperatorFleetSummary;
