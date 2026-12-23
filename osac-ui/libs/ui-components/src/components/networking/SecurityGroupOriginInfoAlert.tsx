import { Link } from 'react-router-dom';
import { Alert } from '@patternfly/react-core';

import { Clusters } from '@osac/types';

import {
  AUTO_NETWORKING_KIND_LABEL,
  AUTO_NETWORKING_RESOURCE_LABEL,
  type NetworkingResourceOrigin,
} from './networking-resource-origin';
import { useGetResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';

interface SecurityGroupOriginInfoAlertProps {
  origin?: NetworkingResourceOrigin;
  labels?: Record<string, string>;
}

const AutoOwnerLink = ({ ownerId }: { ownerId: string }) => {
  const { data, isLoading } = useGetResource(Clusters, { id: ownerId });

  const cluster = data?.object;
  const name = !isLoading && cluster?.metadata?.name ? cluster.metadata.name : ownerId;

  return <Link to={`/clusters/${encodeURIComponent(ownerId)}`}>{name}</Link>;
};

const SecurityGroupOriginInfoAlert = ({ origin, labels }: SecurityGroupOriginInfoAlertProps) => {
  const { t } = useTranslation();

  if (origin === 'default') {
    return (
      <Alert variant="info" isInline title={t('Default security group')}>
        {t(
          'This security group is managed by the system as a tenant default. You can edit its rules, but it cannot be deleted.',
        )}
      </Alert>
    );
  }

  if (origin === 'auto') {
    const ownerId = labels?.[AUTO_NETWORKING_RESOURCE_LABEL];
    const isClusterOwner = labels?.[AUTO_NETWORKING_KIND_LABEL] === 'cluster';

    return (
      <Alert variant="info" isInline title={t('Automatically created')}>
        {ownerId && isClusterOwner ? (
          <>
            {t('Created automatically for cluster')} <AutoOwnerLink ownerId={ownerId} />
            {t(
              '. This security group is deleted together with the cluster, and its rules cannot be edited.',
            )}
          </>
        ) : (
          t(
            'This security group was created automatically for the workload that uses it. Its rules cannot be edited, and it is deleted together with that workload.',
          )
        )}
      </Alert>
    );
  }

  return null;
};

export default SecurityGroupOriginInfoAlert;
