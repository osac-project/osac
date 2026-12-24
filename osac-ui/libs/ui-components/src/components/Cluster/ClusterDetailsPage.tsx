import { useParams } from 'react-router-dom';
import { Code, ConnectError } from '@connectrpc/connect';

import { Clusters } from '@osac/types';

import { useGetResource } from '../../api/use-resource';
import { isUnauthorizedError } from '../../utils/unauthorizedError';
import { ResourceDetailsPageError } from '../Resource/ResourceDetailsPageError';
import { ResourceDetailsPageLoading } from '../Resource/ResourceDetailsPageLoading';
import ClusterDetailsPageContent from './Details/ClusterDetailsPageContent';

export const ClusterDetailsPage = ({ readOnly = false }: { readOnly?: boolean }) => {
  const { clusterId } = useParams() as { clusterId: string };
  const { data, isLoading, isError, isRefetchError, error, refetch } = useGetResource(
    Clusters,
    { id: clusterId },
    { enabled: Boolean(clusterId) },
  );
  const errorCode = error instanceof ConnectError ? error.code : undefined;
  const upgradeAdmissionStale =
    isRefetchError &&
    !isUnauthorizedError(error) &&
    errorCode !== Code.Unauthenticated &&
    errorCode !== Code.PermissionDenied &&
    errorCode !== Code.NotFound;

  if (isLoading) {
    return <ResourceDetailsPageLoading parentTo="/clusters" parentLabel="Clusters" />;
  }

  if (isError && !upgradeAdmissionStale) {
    return (
      <ResourceDetailsPageError
        parentTo="/clusters"
        parentLabel="Clusters"
        resourceLabel="cluster"
        error={error}
        onRetry={() => void refetch()}
      />
    );
  }

  if (!data?.object) {
    return (
      <ResourceDetailsPageError
        parentTo="/clusters"
        parentLabel="Clusters"
        resourceLabel="cluster"
        variant="not-found"
      />
    );
  }

  return (
    <ClusterDetailsPageContent
      cluster={data.object}
      readOnly={readOnly}
      upgradeAdmissionStale={upgradeAdmissionStale}
    />
  );
};
