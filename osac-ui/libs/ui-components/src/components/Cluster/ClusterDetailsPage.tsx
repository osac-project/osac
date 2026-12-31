import { useParams } from 'react-router-dom';
import { Code, ConnectError } from '@connectrpc/connect';

import { Clusters } from '@osac/types';

import ClusterDetailsPageContent from './Details/ClusterDetailsPageContent';
import { useGetResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import { isUnauthorizedError } from '../../utils/unauthorizedError';
import ResourceDetailsPage from '../Resource/ResourceDetailsPage';

export const ClusterDetailsPage = ({ readOnly = false }: { readOnly?: boolean }) => {
  const { t } = useTranslation();
  const { clusterId } = useParams() as { clusterId: string };
  const { data, isLoading, isRefetchError, error, refetch } = useGetResource(
    Clusters,
    { id: clusterId },
    { enabled: Boolean(clusterId) },
  );
  const errorCode = error instanceof ConnectError ? error.code : undefined;
  const upgradeAdmissionStale =
    !readOnly &&
    isRefetchError &&
    !isUnauthorizedError(error) &&
    errorCode !== Code.Unauthenticated &&
    errorCode !== Code.PermissionDenied &&
    errorCode !== Code.NotFound;

  const parent = readOnly
    ? { to: '/admin/infrastructure/add-on-operators', label: t('Add-on operators') }
    : { to: '/clusters', label: t('Clusters') };

  return (
    <ResourceDetailsPage
      isLoading={isLoading}
      error={upgradeAdmissionStale ? undefined : error}
      found={Boolean(data?.object)}
      refetch={refetch}
      parentTo={parent.to}
      parentLabel={parent.label}
      resourceLabel="cluster"
    >
      {data?.object && (
        <ClusterDetailsPageContent
          cluster={data.object}
          readOnly={readOnly}
          parent={parent}
          upgradeAdmissionStale={upgradeAdmissionStale}
        />
      )}
    </ResourceDetailsPage>
  );
};
