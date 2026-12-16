import { useMemo } from 'react';

import { type Cluster, Clusters, type ComputeInstance, ComputeInstances } from '@osac/types';

import { useListResource } from '../use-resource';

export type SecurityGroupConsumerKind = 'virtual machine' | 'cluster';

export interface SecurityGroupConsumer {
  id: string;
  name: string;
  kind: SecurityGroupConsumerKind;
}

const networkAttachmentUsesGroup = (
  attachments: readonly { securityGroups?: readonly { id: string }[] }[],
  securityGroupId: string,
): boolean =>
  attachments.some((attachment) =>
    (attachment.securityGroups ?? []).some((group) => group.id === securityGroupId),
  );

export const findSecurityGroupConsumers = (
  computeInstances: readonly ComputeInstance[],
  clusters: readonly Cluster[],
  securityGroupId: string,
): SecurityGroupConsumer[] => {
  const consumers: SecurityGroupConsumer[] = [];

  for (const computeInstance of computeInstances) {
    if (
      networkAttachmentUsesGroup(computeInstance.spec?.networkAttachments ?? [], securityGroupId)
    ) {
      consumers.push({
        id: computeInstance.id,
        name: computeInstance.metadata?.name ?? computeInstance.id,
        kind: 'virtual machine',
      });
    }
  }

  for (const cluster of clusters) {
    if (
      networkAttachmentUsesGroup(
        cluster.spec?.networkAttachment ? [cluster.spec.networkAttachment] : [],
        securityGroupId,
      )
    ) {
      consumers.push({
        id: cluster.id,
        name: cluster.metadata?.name ?? cluster.id,
        kind: 'cluster',
      });
    }
  }

  return consumers;
};

export const useSecurityGroupConsumers = (securityGroupId: string) => {
  const { data: computeInstancesData, isLoading: isLoadingComputeInstances } =
    useListResource(ComputeInstances);
  const { data: clustersData, isLoading: isLoadingClusters } = useListResource(Clusters);

  const computeInstances = computeInstancesData?.items;
  const clusters = clustersData?.items;

  const consumers = useMemo(
    () => findSecurityGroupConsumers(computeInstances ?? [], clusters ?? [], securityGroupId),
    [computeInstances, clusters, securityGroupId],
  );

  return { consumers, isLoading: isLoadingComputeInstances || isLoadingClusters };
};
