import { Td, Tr } from '@patternfly/react-table';

import { type Cluster, ClusterState, type ClusterVersion } from '@osac/types';
import ClusterResources from '@osac/ui-components/components/Cluster/ListPage/ClusterResources';
import ResourceNameField from '@osac/ui-components/components/Resource/ResourceNameField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ClusterOperatorStatusCell from './ClusterOperatorStatusCell';
import ClusterActionsMenu from '../ClusterActionsMenu';
import { formatClusterCreatedAt } from './clusterDisplay';
import { ClusterStatusLabel } from './ClusterStatusLabel';

export type ClusterTableColumn =
  | 'name'
  | 'status'
  | 'project'
  | 'tenant'
  | 'catalog'
  | 'operators'
  | 'configuration'
  | 'created'
  | 'actions';

interface ClusterTableRowProps {
  cluster: Cluster;
  clusterVersion?: ClusterVersion;
  columnLabels: Record<ClusterTableColumn, string>;
  readOnly?: boolean;
  showOperatorStatus?: boolean;
}

export const ClusterTableRow = ({
  cluster,
  clusterVersion,
  columnLabels,
  readOnly = false,
  showOperatorStatus = false,
}: ClusterTableRowProps) => {
  const { t } = useTranslation();
  const locked = cluster.status?.state === ClusterState.DELETING;

  return (
    <Tr key={cluster.id}>
      <Td dataLabel={columnLabels.name}>
        <ResourceNameField
          resource={cluster}
          detailsUrl={
            locked && !showOperatorStatus
              ? undefined
              : `/clusters/${encodeURIComponent(cluster.id)}`
          }
        />
      </Td>
      <Td dataLabel={columnLabels.status}>
        <ClusterStatusLabel state={cluster.status?.state} />
      </Td>
      {readOnly && <Td dataLabel={columnLabels.tenant}>{cluster.metadata?.tenant || '—'}</Td>}
      <Td dataLabel={columnLabels.project}>{cluster.metadata?.project || t('Default')}</Td>
      {showOperatorStatus && (
        <Td dataLabel={columnLabels.catalog}>
          {cluster.spec?.catalogItem?.name || cluster.spec?.catalogItem?.id || '—'}
        </Td>
      )}
      {showOperatorStatus && (
        <Td dataLabel={columnLabels.operators}>
          <ClusterOperatorStatusCell cluster={cluster} />
        </Td>
      )}
      <Td dataLabel={columnLabels.configuration}>
        <ClusterResources cluster={cluster} clusterVersion={clusterVersion} />
      </Td>
      <Td dataLabel={columnLabels.created}>{formatClusterCreatedAt(cluster.metadata)}</Td>
      {!readOnly && (
        <Td dataLabel={columnLabels.actions} isActionCell>
          {locked ? null : <ClusterActionsMenu cluster={cluster} />}
        </Td>
      )}
    </Tr>
  );
};
