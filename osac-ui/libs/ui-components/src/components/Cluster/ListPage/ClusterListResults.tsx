import type { ReactNode } from 'react';
import { Gallery, GalleryItem, Pagination, Stack, StackItem } from '@patternfly/react-core';

import type { Cluster, ClusterVersion } from '@osac/types';
import { useClusterPage } from '@osac/ui-components/components/Cluster/cluster';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import QueryErrorState from '@osac/ui-components/components/Resource/QueryErrorState';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ClusterCard from './ClusterCard';
import { ClustersTable } from './ClustersTable';

interface ClusterListResultsProps {
  filter?: string;
  viewKey: string;
  resolveClusterVersion: (cluster: Cluster) => ClusterVersion | undefined;
  readOnly: boolean;
  showOperatorStatus: boolean;
  loading: boolean;
  emptyState: ReactNode;
}

const ClusterListResults = ({
  filter,
  viewKey,
  resolveClusterVersion,
  readOnly,
  showOperatorStatus,
  loading,
  emptyState,
}: ClusterListResultsProps) => {
  const { t } = useTranslation();
  const [viewType] = useViewType(viewKey);
  const result = useClusterPage(filter, true);
  const clusters = result.data?.items ?? [];

  if (result.error) {
    return (
      <div role="alert">
        <QueryErrorState
          error={result.error}
          title={t('Could not load clusters')}
          onRetry={() => void result.refetch()}
        />
      </div>
    );
  }

  return (
    <Stack hasGutter>
      <StackItem>
        <ListPageBody isLoading={loading || result.loading}>
          {clusters.length === 0 ? (
            emptyState
          ) : viewType === 'cards' ? (
            <Gallery hasGutter minWidths={{ default: '400px' }} maxWidths={{ default: '400px' }}>
              {clusters.map((cluster) => (
                <GalleryItem key={cluster.id}>
                  <ClusterCard
                    cluster={cluster}
                    clusterVersion={resolveClusterVersion(cluster)}
                    readOnly={readOnly}
                    showOperatorStatus={showOperatorStatus}
                  />
                </GalleryItem>
              ))}
            </Gallery>
          ) : (
            <ClustersTable
              clusters={clusters}
              resolveClusterVersion={resolveClusterVersion}
              readOnly={readOnly}
              showOperatorStatus={showOperatorStatus}
            />
          )}
        </ListPageBody>
      </StackItem>
      {!loading && result.total > 0 && (
        <StackItem>
          <Pagination
            itemCount={result.total}
            perPage={result.perPage}
            perPageOptions={[]}
            page={result.page}
            onSetPage={(_event, nextPage) => result.setPage(nextPage)}
          />
        </StackItem>
      )}
    </Stack>
  );
};

export default ClusterListResults;
