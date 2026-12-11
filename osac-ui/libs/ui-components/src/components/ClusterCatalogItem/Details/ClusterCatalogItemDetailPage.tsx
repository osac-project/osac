import { useState } from 'react';
import { useNavigate, useParams } from 'react-router-dom';
import { Stack, StackItem } from '@patternfly/react-core';

import { ClusterCatalogItems } from '@osac/types';

import ClusterCatalogItemConfiguration from './ClusterCatalogItemConfiguration';
import ClusterCatalogItemDeleteModal from './ClusterCatalogItemDeleteModal';
import { useGetResource } from '../../../api/use-resource';
import { usePermissions } from '../../../hooks/use-permissions';
import { useTranslation } from '../../../hooks/useTranslation';
import { CatalogItemIcon } from '../../../icons';
import { CatalogItemDetailContent } from '../../CatalogItem/Details/CatalogItemDetailContent';
import CatalogItemDetails from '../../CatalogItem/Details/CatalogItemDetails';
import ResourceDetailsPage from '../../Resource/ResourceDetailsPage';
import CatalogAddOnOperatorSummary from '../CatalogAddOnOperatorSummary';

export const ClusterCatalogItemDetailPage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { id = '' } = useParams() as { id: string };
  const [deleteOpen, setDeleteOpen] = useState(false);
  const { data, isLoading, isError, error, refetch } = useGetResource(ClusterCatalogItems, { id });
  const item = data?.object;
  const { allowed: canUpdate, isLoading: checkingUpdate } = usePermissions(
    ClusterCatalogItems,
    'update',
  );

  return (
    <ResourceDetailsPage
      error={isError ? error : undefined}
      found={!!item}
      isLoading={isLoading}
      parentTo="/catalog/clusters"
      parentLabel={t('Catalog')}
      refetch={() => void refetch()}
      resourceLabel={t('cluster catalog item')}
      cardCount={2}
    >
      {item ? (
        <>
          {deleteOpen ? (
            <ClusterCatalogItemDeleteModal
              item={item}
              onClose={() => setDeleteOpen(false)}
              onSuccess={() => navigate('/catalog/clusters')}
            />
          ) : null}
          <CatalogItemDetails
            item={item}
            canEdit={canUpdate && !checkingUpdate}
            onDelete={() => setDeleteOpen(true)}
            titlePrefix={<CatalogItemIcon kind="cluster" isActive />}
          >
            <CatalogItemDetailContent
              item={item}
              configuration={
                <Stack hasGutter>
                  <StackItem>
                    <ClusterCatalogItemConfiguration item={item} />
                  </StackItem>
                  <StackItem>
                    <CatalogAddOnOperatorSummary item={item} showHeading resolveMetadata />
                  </StackItem>
                </Stack>
              }
            />
          </CatalogItemDetails>
        </>
      ) : null}
    </ResourceDetailsPage>
  );
};

export default ClusterCatalogItemDetailPage;
