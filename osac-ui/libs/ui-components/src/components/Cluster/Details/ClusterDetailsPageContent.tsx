import { Divider, Flex, FlexItem, PageSection, Stack, StackItem } from '@patternfly/react-core';

import type { Cluster } from '@osac/types';

import ClusterDetailsActionButtons from './ClusterDetailsActionButtons';
import ClusterDetailsSections from './ClusterDetailsSections';
import { useTranslation } from '../../../hooks/useTranslation';
import { CatalogItemIcon } from '../../../icons';
import { ResourceDetailHeader } from '../../Resource/ResourceDetailHeader';

interface ClusterDetailViewProps {
  cluster: Cluster;
  readOnly?: boolean;
  parent?: { to: string; label: string };
  upgradeAdmissionStale?: boolean;
}

const ClusterDetailsPageContent = ({
  cluster,
  readOnly = false,
  parent,
  upgradeAdmissionStale,
}: ClusterDetailViewProps) => {
  const { t } = useTranslation();

  return (
    <>
      <PageSection hasBodyWrapper={false}>
        <Stack hasGutter>
          <StackItem>
            <Flex
              justifyContent={{ default: 'justifyContentSpaceBetween' }}
              alignItems={{ default: 'alignItemsFlexStart' }}
              flexWrap={{ default: 'wrap' }}
              spaceItems={{ default: 'spaceItemsMd' }}
            >
              <FlexItem>
                <ResourceDetailHeader
                  parents={[parent ?? { to: '/clusters', label: t('Clusters') }]}
                  resourceName={cluster.metadata?.name ?? cluster.id}
                  titlePrefix={<CatalogItemIcon kind="cluster" isActive />}
                />
              </FlexItem>
              {!readOnly && (
                <FlexItem>
                  <ClusterDetailsActionButtons cluster={cluster} />
                </FlexItem>
              )}
            </Flex>
          </StackItem>
          <StackItem>
            <Divider />
          </StackItem>
        </Stack>
      </PageSection>
      <ClusterDetailsSections
        key={cluster.id}
        cluster={cluster}
        readOnly={readOnly}
        upgradeAdmissionStale={upgradeAdmissionStale}
      />
    </>
  );
};

export default ClusterDetailsPageContent;
