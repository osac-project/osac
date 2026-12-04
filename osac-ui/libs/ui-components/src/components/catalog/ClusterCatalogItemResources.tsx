import { useMemo } from 'react';
import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
} from '@patternfly/react-core';

import { ClusterCatalogItem } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import CatalogFieldEditabilityLabel from './CatalogFieldEditabilityLabel';
import { catalogFieldPolicyBehavior } from './catalogFieldPolicyDisplay';
import type { CatalogItemResourceLookups } from './catalogItemResourceLookups';
import {
  clusterCatalogItemFields,
  clusterNodeSetItemsFromPolicy,
  clusterNodeSetMapPolicy,
  clusterVersionReference,
  findClusterVersionForReference,
  formatClusterCatalogNodeSetRow,
  formatClusterCatalogVersionRow,
  primaryClusterCatalogNodeSet,
} from './clusterCatalogItemResourceDisplay';
import CatalogAddOnOperatorSummary from '../ClusterCatalogItem/CatalogAddOnOperatorSummary';
import { GuestOsIcon } from '../shared/GuestOsIcon';

interface ClusterCatalogItemResourcesProps {
  catalogItem: ClusterCatalogItem;
  resourceLookups: CatalogItemResourceLookups;
}

const ClusterCatalogItemResources = ({
  catalogItem,
  resourceLookups,
}: ClusterCatalogItemResourcesProps) => {
  const { t } = useTranslation();
  const fields = clusterCatalogItemFields(catalogItem);
  const versionReference = clusterVersionReference(fields);
  const nodeSetsPolicy = clusterNodeSetMapPolicy(fields);
  const nodeSetItems = clusterNodeSetItemsFromPolicy(nodeSetsPolicy);
  const primaryNodeSet = primaryClusterCatalogNodeSet(nodeSetItems);
  const versionPolicyBehavior = catalogFieldPolicyBehavior(fields?.version);
  const nodeSetsPolicyBehavior = catalogFieldPolicyBehavior(nodeSetsPolicy);

  const { clusterVersions } = resourceLookups;
  const primaryWorker = primaryNodeSet?.nodeSet.worker;
  const hostTypeLabel =
    primaryWorker?.case === 'bareMetal' || primaryWorker?.case === 'virtualMachine'
      ? primaryWorker.value.instanceType?.name
      : undefined;

  const clusterVersion = useMemo(
    () => findClusterVersionForReference(clusterVersions, versionReference),
    [clusterVersions, versionReference],
  );

  const versionLabel = formatClusterCatalogVersionRow(fields, clusterVersion, versionReference);
  const showClusterVersionIcon = Boolean(versionReference || clusterVersion);
  const nodeSetLabel = formatClusterCatalogNodeSetRow(nodeSetsPolicy, primaryNodeSet);

  return (
    <DescriptionList isHorizontal isCompact>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Cluster version')}</DescriptionListTerm>
        <DescriptionListDescription>
          <Flex
            flexWrap={{ default: 'nowrap' }}
            gap={{ default: 'gapXs' }}
            alignItems={{ default: 'alignItemsCenter' }}
          >
            {showClusterVersionIcon ? (
              <FlexItem>
                <GuestOsIcon os="rhel" size="sm" />
              </FlexItem>
            ) : null}
            <FlexItem>{versionLabel || '-'}</FlexItem>
            <FlexItem>
              <CatalogFieldEditabilityLabel behavior={versionPolicyBehavior} />
            </FlexItem>
          </Flex>
        </DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Node set')}</DescriptionListTerm>
        <DescriptionListDescription>
          <Flex flexWrap={{ default: 'nowrap' }} gap={{ default: 'gapXs' }}>
            <FlexItem>{nodeSetLabel || '-'}</FlexItem>
            <FlexItem>
              <CatalogFieldEditabilityLabel behavior={nodeSetsPolicyBehavior} />
            </FlexItem>
          </Flex>
        </DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Host type')}</DescriptionListTerm>
        <DescriptionListDescription>
          <Flex flexWrap={{ default: 'nowrap' }} gap={{ default: 'gapXs' }}>
            <FlexItem>{hostTypeLabel || '-'}</FlexItem>
            <FlexItem>
              <CatalogFieldEditabilityLabel behavior={nodeSetsPolicyBehavior} />
            </FlexItem>
          </Flex>
        </DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Add-on operators')}</DescriptionListTerm>
        <DescriptionListDescription>
          <CatalogAddOnOperatorSummary item={catalogItem} />
        </DescriptionListDescription>
      </DescriptionListGroup>
    </DescriptionList>
  );
};

export default ClusterCatalogItemResources;
