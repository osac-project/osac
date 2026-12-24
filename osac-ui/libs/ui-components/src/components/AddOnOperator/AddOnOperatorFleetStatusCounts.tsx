import { Alert, AlertActionLink, Content, Flex, FlexItem, Spinner } from '@patternfly/react-core';

import { AddOnOperatorInstallState } from '@osac/types';
import type { AddOnOperator } from '@osac/types/private';
import AddOnOperatorInstallStatusLabel from '@osac/ui-components/components/Cluster/AddOnOperatorInstallStatusLabel';
import { useClusters } from '@osac/ui-components/components/Cluster/cluster';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { operatorFleetFilter } from './operatorFleetFilter';

const useFleetStatusCount = (
  operator: AddOnOperator,
  state: AddOnOperatorInstallState,
  poll: boolean,
) => ({
  state,
  query: useClusters(
    { limit: 0, filter: operatorFleetFilter(operator, state) },
    true,
    poll ? undefined : false,
  ),
});

interface AddOnOperatorFleetStatusCountsProps {
  operator: AddOnOperator;
  poll?: boolean;
}

const AddOnOperatorFleetStatusCounts = ({
  operator,
  poll = false,
}: AddOnOperatorFleetStatusCountsProps) => {
  const { t } = useTranslation();
  const counts = [
    useFleetStatusCount(operator, AddOnOperatorInstallState.INSTALLED, poll),
    useFleetStatusCount(operator, AddOnOperatorInstallState.FAILED, poll),
    useFleetStatusCount(operator, AddOnOperatorInstallState.INSTALLING, poll),
    useFleetStatusCount(operator, AddOnOperatorInstallState.PENDING, poll),
  ];

  if (counts.some(({ query }) => query.isPending || query.isPlaceholderData)) {
    return <Spinner size="sm" aria-label={t('Loading installation status counts…')} />;
  }

  const errors = counts.filter(({ query }) => query.isError);
  if (errors.length > 0) {
    return (
      <Alert
        isInline
        isLiveRegion
        variant="danger"
        title={t('Could not load installation status counts')}
        actionLinks={
          <AlertActionLink
            onClick={() => {
              for (const { query } of errors) {
                void query.refetch();
              }
            }}
          >
            {t('Retry')}
          </AlertActionLink>
        }
      />
    );
  }

  const countsWithOutcomes = counts.filter(({ query }) => (query.data?.total ?? 0) > 0);
  if (countsWithOutcomes.length === 0) {
    return <Content component="p">{t('No installation outcomes reported.')}</Content>;
  }

  return (
    <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
      {countsWithOutcomes.map(({ state, query }) => (
        <FlexItem key={state}>
          <AddOnOperatorInstallStatusLabel state={state} count={query.data?.total} />
        </FlexItem>
      ))}
    </Flex>
  );
};

export default AddOnOperatorFleetStatusCounts;
