import { useParams } from 'react-router-dom';

import { Clusters } from '@osac/types';

import { useGetResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import ResourceDetailsPage from '../Resource/ResourceDetailsPage';
import ClusterDetailsPageContent from './Details/ClusterDetailsPageContent';

export const ClusterDetailsPage = ({ readOnly = false }: { readOnly?: boolean }) => {
  const { t } = useTranslation();
  const { clusterId } = useParams() as { clusterId: string };
  const { data, isLoading, error, refetch } = useGetResource(
    Clusters,
    { id: clusterId },
    { enabled: Boolean(clusterId) },
  );
  const parent = readOnly
    ? { to: '/admin/infrastructure/add-on-operators', label: t('Add-on operators') }
    : { to: '/clusters', label: t('Clusters') };

  return (
    <ResourceDetailsPage
      isLoading={isLoading}
      error={error}
      found={Boolean(data?.object)}
      refetch={refetch}
      parentTo={parent.to}
      parentLabel={parent.label}
      resourceLabel="cluster"
    >
      {data?.object && (
        <ClusterDetailsPageContent cluster={data.object} readOnly={readOnly} parent={parent} />
      )}
    </ResourceDetailsPage>
  );
};
