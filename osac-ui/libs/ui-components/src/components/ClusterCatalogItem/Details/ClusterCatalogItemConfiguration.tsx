import {
  Content,
  DescriptionList,
  Split,
  SplitItem,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import type { ClusterCatalogItem } from '@osac/types';

import { useTranslation } from '../../../hooks/useTranslation';
import { displayValue } from '../../../utils/detailFormatters';
import CatalogFieldEditabilityLabel from '../../catalog/CatalogFieldEditabilityLabel';
import {
  catalogFieldPolicyBehavior,
  catalogFieldPolicyIsConfigured,
  catalogFieldPolicyValue,
} from '../../catalog/catalogFieldPolicyDisplay';
import { formatClusterCatalogVersionLabel } from '../../catalog/clusterCatalogItemResourceDisplay';
import { CatalogConfigurationRow } from '../../CatalogItem/Details/CatalogConfigurationRow';
import CatalogNodeSets from '../../CatalogItem/Details/CatalogNodeSets';

interface ClusterCatalogItemConfigurationProps {
  item: ClusterCatalogItem;
}

const ClusterCatalogItemConfiguration = ({ item }: ClusterCatalogItemConfigurationProps) => {
  const { t } = useTranslation();
  const fields = item.fields;
  const versionPolicy = fields?.version;
  const versionReference = catalogFieldPolicyValue(fields?.version);
  const nodeSetsPolicy = fields?.nodeSets;
  const network = fields?.network;
  const versionBehavior = catalogFieldPolicyBehavior(versionPolicy);
  const hasOtherConfiguredField = [nodeSetsPolicy, network?.podCidr, network?.serviceCidr].some(
    catalogFieldPolicyIsConfigured,
  );

  if (!versionBehavior && !hasOtherConfiguredField) {
    return <Content component="p">{t('No governed configuration')}</Content>;
  }

  return (
    <Stack hasGutter>
      {versionBehavior ? (
        <>
          <StackItem>
            <Split hasGutter>
              <SplitItem isFilled>
                <Title headingLevel="h3" size="md">
                  {t('Cluster version')}
                </Title>
              </SplitItem>
              <SplitItem>
                <CatalogFieldEditabilityLabel behavior={versionBehavior} />
              </SplitItem>
            </Split>
          </StackItem>
          <StackItem>
            {versionReference
              ? displayValue(formatClusterCatalogVersionLabel(undefined, versionReference))
              : t('Not set')}
          </StackItem>
        </>
      ) : null}
      {hasOtherConfiguredField ? (
        <StackItem>
          <DescriptionList isCompact>
            <CatalogNodeSets policy={nodeSetsPolicy} />
            <CatalogConfigurationRow
              label={t('Pod CIDR')}
              value={displayValue(catalogFieldPolicyValue(network?.podCidr))}
              policy={network?.podCidr}
            />
            <CatalogConfigurationRow
              label={t('Service CIDR')}
              value={displayValue(catalogFieldPolicyValue(network?.serviceCidr))}
              policy={network?.serviceCidr}
            />
          </DescriptionList>
        </StackItem>
      ) : null}
    </Stack>
  );
};

export default ClusterCatalogItemConfiguration;
