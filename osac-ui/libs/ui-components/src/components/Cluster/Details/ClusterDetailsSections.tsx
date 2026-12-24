import { Divider, PageSection, Stack, StackItem, Title } from '@patternfly/react-core';

import type { Cluster } from '@osac/types';

import ClusterAddOnOperatorsCard from './ClusterAddOnOperatorsCard';
import { ClusterConfigurationCard } from './ClusterConfigurationCard';
import ClusterDetailsSummary from './ClusterDetailsSummary';
import ClusterLifecycleSection from './ClusterLifecycleSection';
import ClusterNetworkingCard from './ClusterNetworkingCard';
import ClusterNetworkingSection from './ClusterNetworkingSection';
import { useTranslation } from '../../../hooks/useTranslation';
import { ResourceConditionsTable } from '../../Resource/ResourceConditionsTable';

import './cluster-details.css';

interface ClusterDetailsSectionsProps {
  cluster: Cluster;
  readOnly?: boolean;
  upgradeAdmissionStale?: boolean;
}

const ClusterDetailsSections = ({
  cluster,
  readOnly = false,
  upgradeAdmissionStale,
}: ClusterDetailsSectionsProps) => {
  const { t } = useTranslation();

  return (
    <PageSection hasBodyWrapper={false} className="cluster-details">
      <div className="cluster-details__grid">
        <Stack hasGutter className="cluster-details__main pf-v6-u-min-width">
          <StackItem>
            <div className="cluster-details__overview-grid">
              <ClusterDetailsSummary cluster={cluster} />
              <ClusterLifecycleSection cluster={cluster} />
            </div>
          </StackItem>
          <StackItem>
            <Divider />
          </StackItem>
          <StackItem>
            <Stack hasGutter>
              <StackItem>
                <Title headingLevel="h2" size="lg">
                  {t('Networking')}
                </Title>
              </StackItem>
              <StackItem className="cluster-details__networking-table">
                <ClusterNetworkingCard cluster={cluster} />
              </StackItem>
            </Stack>
          </StackItem>
          <StackItem>
            <Divider />
          </StackItem>
          <StackItem>
            <ClusterAddOnOperatorsCard cluster={cluster} />
          </StackItem>
          <StackItem>
            <Divider />
          </StackItem>
          <StackItem>
            <Stack hasGutter className="cluster-details__conditions">
              <StackItem>
                <Title headingLevel="h2" size="lg">
                  {t('Conditions')}
                </Title>
              </StackItem>
              <StackItem>
                <ResourceConditionsTable
                  ariaLabel={t('Cluster conditions')}
                  conditions={cluster.status?.conditions ?? []}
                  conditionResourceKind="cluster"
                />
              </StackItem>
            </Stack>
          </StackItem>
        </Stack>
        <Stack hasGutter className="cluster-details__rail pf-v6-u-min-width">
          <StackItem>
            <ClusterConfigurationCard
              cluster={cluster}
              readOnly={readOnly}
              upgradeAdmissionStale={upgradeAdmissionStale}
            />
          </StackItem>
          {!readOnly && (
            <StackItem>
              <ClusterNetworkingSection cluster={cluster} />
            </StackItem>
          )}
        </Stack>
      </div>
    </PageSection>
  );
};

export default ClusterDetailsSections;
