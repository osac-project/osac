import type { TFunction } from 'i18next';

import {
  type Cluster,
  ClusterState,
  type ClusterUpgradeHistoryEntry,
  ClusterUpgradeState,
  Metadata,
} from '@osac/types';

export const CLUSTER_STATUS_FILTER_VALUES = [
  'progressing',
  'ready',
  'failed',
  'deleting',
  'delete-failed',
] as const;

export type ClusterStatusFilterValues = (typeof CLUSTER_STATUS_FILTER_VALUES)[number];

const CLUSTER_STATUS_FILTER_TO_STATE: Record<ClusterStatusFilterValues, ClusterState> = {
  progressing: ClusterState.PROGRESSING,
  ready: ClusterState.READY,
  failed: ClusterState.FAILED,
  deleting: ClusterState.DELETING,
  'delete-failed': ClusterState.DELETE_FAILED,
};

export const clusterStatusFilterToState = (filter: ClusterStatusFilterValues): ClusterState =>
  CLUSTER_STATUS_FILTER_TO_STATE[filter];

export const isClusterStatusFilter = (value: string): value is ClusterStatusFilterValues =>
  CLUSTER_STATUS_FILTER_VALUES.includes(value as ClusterStatusFilterValues);

export const clusterStatusFilterLabel = (
  filter: ClusterStatusFilterValues,
  t: TFunction,
): string => {
  switch (filter) {
    case 'progressing':
      return t('Progressing');
    case 'ready':
      return t('Ready');
    case 'failed':
      return t('Failed');
    case 'deleting':
      return t('Deleting');
    case 'delete-failed':
      return t('Delete failed');
  }
};

export const getClusterUpgradeHistory = (cluster: Cluster): ClusterUpgradeHistoryEntry[] =>
  cluster.status?.upgradeHistory ?? [];

export const getActiveClusterUpgrade = (
  cluster: Cluster,
): ClusterUpgradeHistoryEntry | undefined => {
  const latestAttempt = getClusterUpgradeHistory(cluster)[0];
  if (
    latestAttempt?.state === ClusterUpgradeState.PENDING ||
    latestAttempt?.state === ClusterUpgradeState.PROGRESSING ||
    latestAttempt?.state === ClusterUpgradeState.TIMED_OUT
  ) {
    return latestAttempt;
  }
  return undefined;
};

const CARD_CREATED_FORMAT = new Intl.DateTimeFormat('en-US', {
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
});

export const formatClusterCreatedAt = (value?: Metadata): string => {
  const timestamp = value?.creationTimestamp;
  if (!timestamp?.seconds) {
    return '—';
  }

  const date = new Date(
    Number(timestamp.seconds) * 1000 + Math.floor((timestamp.nanos ?? 0) / 1_000_000),
  );
  if (Number.isNaN(date.getTime())) {
    return '—';
  }

  return CARD_CREATED_FORMAT.format(date);
};
