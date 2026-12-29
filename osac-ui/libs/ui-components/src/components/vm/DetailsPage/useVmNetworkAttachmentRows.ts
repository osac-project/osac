import { useMemo } from 'react';

import { type ComputeInstance, SecurityGroups, Subnets, VirtualNetworks } from '@osac/types';

import { useListResource } from '../../../api/use-resource';
import { formatResourceIdForReview, resourceDisplayName } from '../../networking/networking';

export interface VmNetworkResource {
  id: string;
  name: string;
}

export type VmNetworkAttachmentRow = {
  virtualNetwork?: VmNetworkResource;
  subnet: string;
  securityGroups: VmNetworkResource[];
  internalIp: string;
};

const findResourceReference = (
  id: string | undefined,
  resources: Array<{ id: string; metadata?: { name?: string } }>,
): VmNetworkResource | undefined => {
  if (!id) {
    return undefined;
  }

  const resource = resources.find((item) => item.id === id);
  return { id, name: resourceDisplayName(resource?.metadata, id) };
};

export const useVmNetworkAttachmentRows = (vm: ComputeInstance): VmNetworkAttachmentRow[] => {
  const { data: virtualNetworksResponse } = useListResource(VirtualNetworks);
  const virtualNetworks = virtualNetworksResponse?.items;
  const { data: subnetsResponse } = useListResource(Subnets);
  const subnets = subnetsResponse?.items;
  const { data: securityGroupsResponse } = useListResource(SecurityGroups);
  const securityGroups = securityGroupsResponse?.items;

  return useMemo((): VmNetworkAttachmentRow[] => {
    const attachments = vm.spec?.networkAttachments ?? [];
    const attachmentStatuses = vm.status?.computeNetworkAttachmentStatuses ?? [];
    // With provider networking disabled, the operator names the primary NIC
    // "default" and leaves the attachment status empty, so fall back to that
    // interface's address when the attachment-specific status has no address
    // (OSAC-8719). The API accepts at most one network attachment.
    const defaultInterfaceIp =
      vm.status?.interfaces?.find((iface) => iface.name === 'default')?.ipAddress || '';
    return attachments.map((attachment) => {
      const subnet = subnets?.find((item) => item.id === attachment.subnet?.id);
      const virtualNetworkId = subnet?.spec?.virtualNetwork?.id ?? '';
      const attachmentStatus = attachmentStatuses.find(
        (status) => status.subnetRef === attachment.subnet?.id,
      );
      const internalIp = attachmentStatus?.ipAddress || defaultInterfaceIp;
      return {
        virtualNetwork: findResourceReference(virtualNetworkId, virtualNetworks ?? []),
        subnet: formatResourceIdForReview(attachment.subnet?.id ?? '', subnets ?? []),
        securityGroups: (attachment.securityGroups ?? [])
          .map(({ id }) => findResourceReference(id, securityGroups ?? []))
          .filter((resource): resource is VmNetworkResource => resource !== undefined),
        internalIp: internalIp || '-',
      };
    });
  }, [vm.spec?.networkAttachments, vm.status, subnets, virtualNetworks, securityGroups]);
};
