import { useCallback, useEffect, useState } from 'react';

import { Clusters, Secrets } from '@osac/types';
import type { ClustersListRequest } from '@osac/types';

import { useApiFetch } from '../api-context';
import { useListResource } from '../use-resource';

export const useClusters = (
  request: Pick<ClustersListRequest, 'filter' | 'limit' | 'offset'>,
  enabled: boolean,
  refetchInterval?: false,
) =>
  useListResource(Clusters, request, {
    enabled,
    ...(refetchInterval === false ? { refetchInterval } : {}),
  });

const CLUSTER_PAGE_SIZE = 10;

export const useClusterPage = (filter: string | undefined, enabled: boolean) => {
  const [page, setPage] = useState(1);
  const query = useClusters(
    { filter, limit: CLUSTER_PAGE_SIZE, offset: (page - 1) * CLUSTER_PAGE_SIZE },
    enabled,
  );
  const total = query.data?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / CLUSTER_PAGE_SIZE));
  const pageOutOfRange = Boolean(query.data && !query.isPlaceholderData && page > lastPage);

  useEffect(() => {
    if (pageOutOfRange) {
      setPage(lastPage);
    }
  }, [lastPage, pageOutOfRange]);

  return {
    ...query,
    loading: query.isLoading || query.isPlaceholderData || pageOutOfRange,
    page,
    perPage: CLUSTER_PAGE_SIZE,
    setPage,
    total,
  };
};

const triggerDownload = (content: string, filename: string) => {
  const blob = new Blob([content], { type: 'application/octet-stream' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
};

export const useDownloadKubeconfig = () => {
  const client = useApiFetch(Secrets);
  const [isPending, setIsPending] = useState(false);
  const [error, setError] = useState<unknown>();

  const download = useCallback(
    async (kubeconfigSecretId: string, clusterName: string) => {
      setIsPending(true);
      setError(undefined);
      try {
        const resp = await client.get({ id: kubeconfigSecretId });
        const bytes = resp.object?.data.kubeconfig;
        if (!bytes) {
          throw new Error('Kubeconfig secret is missing kubeconfig data');
        }
        triggerDownload(new TextDecoder().decode(bytes), `${clusterName}-kubeconfig.yaml`);
      } catch (e) {
        setError(e);
      } finally {
        setIsPending(false);
      }
    },
    [client],
  );

  return { download, isPending, error, setError };
};

export const useFetchClusterPassword = (passwordSecretId: string) => {
  const client = useApiFetch(Secrets);
  const [isPending, setIsPending] = useState(false);
  const [error, setError] = useState<unknown>();
  const [password, setPassword] = useState<string>();
  const [resetId, setResetId] = useState<number>(0);

  useEffect(() => {
    if (!passwordSecretId) {
      setPassword(undefined);
      return;
    }

    const controller = new AbortController();
    (async () => {
      setIsPending(true);
      setError(undefined);
      try {
        const resp = await client.get({ id: passwordSecretId }, { signal: controller.signal });
        const bytes = resp.object?.data.password;
        setPassword(bytes ? new TextDecoder().decode(bytes) : undefined);
      } catch (e) {
        if (!controller.signal.aborted) {
          setError(e);
        }
      } finally {
        if (!controller.signal.aborted) {
          setIsPending(false);
        }
      }
    })();
  }, [client, resetId, passwordSecretId]);

  const retry = useCallback(() => {
    setPassword(undefined);
    setResetId((id) => id + 1);
  }, []);

  return { password, isPending, error, retry };
};
