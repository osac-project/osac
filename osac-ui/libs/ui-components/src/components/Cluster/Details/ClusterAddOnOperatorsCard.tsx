import { Content, Divider, Stack, StackItem, Title } from '@patternfly/react-core';

import type { Cluster } from '@osac/types';

import ClusterAddOnOperatorStatus from './ClusterAddOnOperatorStatus';
import { useTranslation } from '../../../hooks/useTranslation';

interface ClusterAddOnOperatorsCardProps {
  cluster: Cluster;
}

const ClusterAddOnOperatorsCard = ({ cluster }: ClusterAddOnOperatorsCardProps) => {
  const { t } = useTranslation();
  const statuses = cluster.status?.addOnOperators ?? [];
  const references = cluster.spec?.addOnOperators?.items ?? [];

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Add-on operators')}
        </Title>
      </StackItem>
      <StackItem>
        {statuses.length === 0 ? (
          <Content component="p">{t('No add-on operator status reported.')}</Content>
        ) : (
          <Stack hasGutter>
            {statuses.map((status, index) => {
              const matches = references.filter((reference) => reference.name === status.name);
              return (
                <StackItem key={`${status.name}-${index}`}>
                  {index > 0 && <Divider className="pf-v6-u-mb-md" />}
                  <ClusterAddOnOperatorStatus
                    status={status}
                    reference={matches.length === 1 ? matches[0] : undefined}
                  />
                </StackItem>
              );
            })}
          </Stack>
        )}
      </StackItem>
    </Stack>
  );
};

export default ClusterAddOnOperatorsCard;
