import { useState } from 'react';
import {
  Button,
  Content,
  ExpandableSection,
  Spinner,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { Clusters } from '@osac/types';
import type { AddOnOperator } from '@osac/types/private';
import { useClusters } from '@osac/ui-components/components/Cluster/cluster';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorFleetStatusCounts from './AddOnOperatorFleetStatusCounts';
import { operatorFleetFilter } from './operatorFleetFilter';

interface AddOnOperatorFleetSummaryProps {
  operator: AddOnOperator;
  clusterTotal?: number;
}

const AddOnOperatorFleetSummary = ({ operator, clusterTotal }: AddOnOperatorFleetSummaryProps) => {
  const { t } = useTranslation();
  const [expanded, setExpanded] = useState(false);
  const permission = usePermissions(Clusters, 'list');
  const isCard = clusterTotal === undefined;
  const fleet = useClusters(
    { limit: 0, filter: operatorFleetFilter(operator) },
    permission.allowed && isCard,
    false,
  );

  if (
    permission.isLoading ||
    (permission.allowed && isCard && (fleet.isPending || fleet.isPlaceholderData))
  ) {
    return <Spinner size="sm" aria-label={t('Loading fleet summary…')} />;
  }

  if (!permission.allowed || (isCard && fleet.isError)) {
    return (
      <Content component="p" role="alert">
        {t('Fleet summary unavailable.')}
        {permission.allowed && (
          <>
            {' '}
            <Button variant="link" isInline onClick={() => void fleet.refetch()}>
              {t('Retry')}
            </Button>
          </>
        )}
      </Content>
    );
  }

  const total = clusterTotal ?? fleet.data?.total;
  return (
    <Stack hasGutter className="pf-v6-u-h-auto">
      <StackItem>
        <Content component="p">
          {t('Fleet')}:{' '}
          {total === 0
            ? t('No clusters yet')
            : total === 1
              ? t('1 cluster')
              : t('{{clusterCount}} clusters', { clusterCount: total })}
        </Content>
      </StackItem>
      {Boolean(total) && operator.metadata?.name && (
        <StackItem>
          {isCard ? (
            <ExpandableSection
              toggleText={t('Installation status counts')}
              toggleAriaLabel={t('Installation status counts for {{operator}}', {
                operator: operator.title || operator.id,
              })}
              isExpanded={expanded}
              onToggle={(_event, isExpanded) => setExpanded(isExpanded)}
            >
              {expanded && <AddOnOperatorFleetStatusCounts operator={operator} />}
            </ExpandableSection>
          ) : (
            <AddOnOperatorFleetStatusCounts operator={operator} poll />
          )}
        </StackItem>
      )}
    </Stack>
  );
};

export default AddOnOperatorFleetSummary;
