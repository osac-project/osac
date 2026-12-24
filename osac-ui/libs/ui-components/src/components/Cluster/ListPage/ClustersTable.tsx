import { useMemo } from 'react';
import { Table, Tbody, Th, Thead, Tr } from '@patternfly/react-table';

import { type Cluster, type ClusterVersion } from '@osac/types';

import { ClusterTableRow } from './ClusterTableRow';
import { useTranslation } from '../../../hooks/useTranslation';

interface ClustersTableProps {
  clusters: Cluster[];
  readOnly?: boolean;
  showOperatorStatus?: boolean;
  resolveClusterVersion: (cluster: Cluster) => ClusterVersion | undefined;
}

export const ClustersTable = ({
  clusters,
  resolveClusterVersion,
  readOnly = false,
  showOperatorStatus = false,
}: ClustersTableProps) => {
  const { t } = useTranslation();

  const columnLabels = useMemo(
    () => ({
      name: t('Name'),
      status: t('Status'),
      project: t('Project'),
      tenant: t('Tenant'),
      catalog: t('Catalog item'),
      operators: t('Operator failures'),
      configuration: t('Configuration'),
      created: t('Created'),
      actions: t('Actions'),
    }),
    [t],
  );

  return (
    <Table aria-label={t('Clusters')} variant="compact" borders>
      <Thead>
        <Tr>
          <Th>{columnLabels.name}</Th>
          <Th>{columnLabels.status}</Th>
          {readOnly && <Th>{columnLabels.tenant}</Th>}
          <Th>{columnLabels.project}</Th>
          {showOperatorStatus && <Th>{columnLabels.catalog}</Th>}
          {showOperatorStatus && <Th>{columnLabels.operators}</Th>}
          <Th>{columnLabels.configuration}</Th>
          <Th>{columnLabels.created}</Th>
          {!readOnly && <Th aria-label={columnLabels.actions} />}
        </Tr>
      </Thead>
      <Tbody>
        {clusters.map((cluster) => (
          <ClusterTableRow
            key={cluster.id}
            cluster={cluster}
            clusterVersion={resolveClusterVersion(cluster)}
            columnLabels={columnLabels}
            readOnly={readOnly}
            showOperatorStatus={showOperatorStatus}
          />
        ))}
      </Tbody>
    </Table>
  );
};
